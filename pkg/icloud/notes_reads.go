package icloud

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"unicode/utf8"

	"github.com/oapi-codegen/nullable"
	"github.com/portpowered/go-icloud/pkg/dependencies/webtransport"
	"github.com/portpowered/go-icloud/pkg/dependencymodels/cloudkit"
)

const notesZoneName = "Notes"
const notesZoneType = "REGULAR_CUSTOM_ZONE"

// NotesReader provides stateless access to the account's private Notes zone.
type NotesReader interface {
	ListNotesPage(context.Context, NotesPageRequest) (*NotesPage, error)
	GetNote(context.Context, AuthContext, string) (*Note, error)
}

var _ NotesReader = (*SDK)(nil)

// NoteSummary is a note's identity and searchable metadata.
type NoteSummary struct {
	ID       string
	FolderID string
	Title    string
	Snippet  string
}

// NoteFolder identifies a folder and its parent when present.
type NoteFolder struct {
	ID       string
	ParentID string
	Title    string
}

// NotesPageRequest reads one changes page. The caller owns the cursor.
type NotesPageRequest struct {
	Auth   AuthContext
	Cursor string
}

// NotesPage contains notes and folders from one provider page. More pages may
// exist even when no items of the caller's selected type are in this page.
type NotesPage struct {
	Notes      []NoteSummary
	Folders    []NoteFolder
	NextCursor string
	Metadata   ResponseMetadata
}

// Note contains the plain-text body of a note and its response metadata.
type Note struct {
	Summary  NoteSummary
	Body     string
	Metadata ResponseMetadata
}

// ListNotesPage reads one bounded page of folder and note metadata.
func (sdk *SDK) ListNotesPage(ctx context.Context, request NotesPageRequest) (*NotesPage, error) {
	const op = "ListNotesPage"
	boundary, err := accountRequestContext(request.Auth)
	if err != nil {
		return nil, newClientError(op, Configuration, 0, nil, nil, err)
	}
	boundary.Origin = request.Auth.NotesServiceURL
	zone := cloudkit.CKZoneChangesZoneReq{
		ZoneID:             cloudkit.CKZoneID{ZoneName: notesZoneName, ZoneType: nullable.NewNullableWithValue(notesZoneType)},
		DesiredKeys:        nullable.NewNullableWithValue([]string{"TitleEncrypted", "SnippetEncrypted", "Deleted", "Folder", "ParentFolder"}),
		DesiredRecordTypes: nullable.NewNullableWithValue([]string{"Note", "PasswordProtectedNote", "Folder"}),
		Reverse:            nullable.NewNullableWithValue(true),
	}
	if request.Cursor != "" {
		zone.SyncToken.Set(request.Cursor)
	}
	data, response, err := sdk.web.NotesChanges(ctx, boundary, cloudkit.CKZoneChangesRequest{
		Zones: []cloudkit.CKZoneChangesZoneReq{zone}, ResultsLimit: nullable.NewNullableWithValue(int64(100)),
	})
	if err != nil {
		return nil, adaptFailure(op, err)
	}
	page := &NotesPage{Notes: []NoteSummary{}, Folders: []NoteFolder{}, Metadata: publicMetadata(response)}
	if data.Zones == nil || len(*data.Zones) != 1 {
		return nil, personalReadFailure(op, InvalidResponse, page.Metadata, errors.New("expected a single Notes zone"))
	}
	found := (*data.Zones)[0]
	if found.ZoneID.ZoneName != notesZoneName || found.Records == nil {
		return nil, personalReadFailure(op, InvalidResponse, page.Metadata, errors.New("Notes zone or record array missing"))
	}
	if more, _ := found.MoreComing.Get(); more {
		if found.SyncToken == "" || found.SyncToken == request.Cursor {
			return nil, personalReadFailure(op, InvalidResponse, page.Metadata, errors.New("Notes cursor did not advance"))
		}
		page.NextCursor = found.SyncToken
	}
	for _, item := range *found.Records {
		decoded, err := webtransport.DecodeReminderEventRecord(item)
		if err == nil {
			err = appendNoteRecord(page, decoded)
		}
		if err != nil {
			return nil, personalReadFailure(op, InvalidResponse, page.Metadata, err)
		}
	}
	return page, nil
}

func appendNoteRecord(page *NotesPage, item *webtransport.ReminderEventRecord) error {
	if item.Failure != nil {
		return errors.New("Notes zone contains a failed record")
	}
	record := item.Record
	if record == nil || noteDeleted(record) {
		return nil
	}
	switch record.RecordType {
	case "Note", "PasswordProtectedNote":
		summary, err := noteSummary(record)
		if err != nil {
			return err
		}
		page.Notes = append(page.Notes, summary)
	case "Folder":
		title, err := noteFieldText(record, "TitleEncrypted")
		if err != nil {
			return err
		}
		page.Folders = append(page.Folders, NoteFolder{ID: record.RecordName, ParentID: noteParent(record, "ParentFolder"), Title: title})
	}
	return nil
}

// GetNote fetches a single record by ID and decodes its plain-text body.
func (sdk *SDK) GetNote(ctx context.Context, auth AuthContext, id string) (*Note, error) {
	const op = "GetNote"
	if id == "" {
		return nil, newClientError(op, Configuration, 0, nil, nil, errors.New("note ID is required"))
	}
	boundary, err := accountRequestContext(auth)
	if err != nil {
		return nil, newClientError(op, Configuration, 0, nil, nil, err)
	}
	boundary.Origin = auth.NotesServiceURL
	data, response, err := sdk.web.NotesLookup(ctx, boundary, cloudkit.CKLookupRequest{
		ZoneID:  cloudkit.CKZoneIDReq{ZoneName: notesZoneName},
		Records: []cloudkit.CKLookupDescriptor{{RecordName: id}},
	})
	if err != nil {
		return nil, adaptFailure(op, err)
	}
	metadata := publicMetadata(response)
	if len(data.Records) != 1 {
		return nil, personalReadFailure(op, InvalidResponse, metadata, errors.New("expected one exact note record"))
	}
	item, err := webtransport.DecodeReminderLookupRecord(data.Records[0])
	if err != nil {
		return nil, personalReadFailure(op, InvalidResponse, metadata, err)
	}
	record := item.Record
	if record == nil || record.RecordType == "PasswordProtectedNote" || noteDeleted(record) {
		return nil, personalReadFailure(op, Unavailable, metadata, errors.New("note is unavailable or locked"))
	}
	if record.RecordName != id || record.RecordType != "Note" {
		return nil, personalReadFailure(op, InvalidResponse, metadata, errors.New("unexpected note record"))
	}
	summary, err := noteSummary(record)
	if err != nil {
		return nil, personalReadFailure(op, InvalidResponse, metadata, err)
	}
	content, err := noteFieldBytes(record, "TextDataEncrypted")
	if err != nil {
		return nil, personalReadFailure(op, InvalidResponse, metadata, err)
	}
	if len(content) == 0 {
		return nil, personalReadFailure(op, Unavailable, metadata, errors.New("note body is unavailable"))
	}
	body, err := decodeNoteBody(content)
	if err != nil {
		return nil, personalReadFailure(op, InvalidResponse, metadata, err)
	}
	return &Note{Summary: summary, Body: body, Metadata: metadata}, nil
}

func noteSummary(record *cloudkit.CKRecord) (NoteSummary, error) {
	title, err := noteFieldText(record, "TitleEncrypted")
	if err != nil {
		return NoteSummary{}, err
	}
	snippet, err := noteFieldText(record, "SnippetEncrypted")
	if err != nil {
		return NoteSummary{}, err
	}
	return NoteSummary{ID: record.RecordName, FolderID: noteParent(record, "Folder"), Title: title, Snippet: snippet}, nil
}

func noteParent(record *cloudkit.CKRecord, field string) string {
	if parent, err := record.Parent.Get(); err == nil && parent.RecordName != "" {
		return parent.RecordName
	}
	var parent cloudkit.CKParent
	_ = json.Unmarshal(noteField(record, field), &parent)
	return parent.RecordName
}

func noteDeleted(record *cloudkit.CKRecord) bool {
	deleted, _ := record.Deleted.Get()
	if deleted {
		return true
	}
	switch string(noteField(record, "Deleted")) {
	case "true", "1":
		return true
	}
	return false
}

func noteField(record *cloudkit.CKRecord, name string) json.RawMessage {
	if record.Fields == nil {
		return nil
	}
	field, exists := (*record.Fields)[name]
	if !exists {
		return nil
	}
	var value struct {
		Value json.RawMessage `json:"value"`
	}
	raw, err := field.MarshalJSON()
	if err != nil || json.Unmarshal(raw, &value) != nil {
		return nil
	}
	return value.Value
}

func noteFieldText(record *cloudkit.CKRecord, name string) (string, error) {
	value, err := noteFieldBytes(record, name)
	if err != nil {
		return "", err
	}
	if !utf8.Valid(value) {
		return "", errors.New("invalid UTF-8 in note metadata")
	}
	return string(value), nil
}

func noteFieldBytes(record *cloudkit.CKRecord, name string) ([]byte, error) {
	raw := noteField(record, name)
	if len(raw) == 0 {
		return nil, nil
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil, err
	}
	return base64.StdEncoding.DecodeString(value)
}
