package icloud

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"unicode/utf8"

	"github.com/oapi-codegen/nullable"
	"github.com/portpowered/go-icloud/pkg/dependencies/webtransport"
	"github.com/portpowered/go-icloud/pkg/dependencymodels/cloudkit"
)

var (
	errNotesZoneCount       = errors.New("expected a single Notes zone")
	errNotesZoneShape       = errors.New("notes zone or record array missing")
	errNotesCursor          = errors.New("notes cursor did not advance")
	errNotesRecord          = errors.New("notes zone contains a failed record")
	errNoteID               = errors.New("note ID is required")
	errNoteLookupShape      = errors.New("expected one exact note record")
	errNoteUnavailable      = errors.New("note is unavailable or locked")
	errNoteLookupMismatch   = errors.New("unexpected note record")
	errNoteBodyUnavailable  = errors.New("note body is unavailable")
	errNoteMetadataEncoding = errors.New("invalid UTF-8 in note metadata")
)

const notesZoneName = "Notes"
const notesZoneType = "REGULAR_CUSTOM_ZONE"
const protectedNoteRecordType = "PasswordProtectedNote"

// NotesReader provides stateless access to the account's private Notes zone.
type NotesReader interface {
	ListNotesPage(ctx context.Context, request NotesPageRequest) (*NotesPage, error)
	GetNote(ctx context.Context, auth AuthContext, noteID string) (*Note, error)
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
	const operation = "ListNotesPage"

	boundary, err := accountRequestContext(request.Auth)
	if err != nil {
		return nil, newClientError(operation, Configuration, 0, nil, nil, err)
	}

	boundary.Origin = request.Auth.NotesServiceURL

	zone := cloudkit.CKZoneChangesZoneReq{
		ZoneID: cloudkit.CKZoneID{
			ZoneName: notesZoneName, ZoneType: nullable.NewNullableWithValue(notesZoneType),
			OwnerRecordName: nil, AdditionalProperties: nil,
		},
		DesiredKeys: nullable.NewNullableWithValue([]string{
			"TitleEncrypted", "SnippetEncrypted", "Deleted", "Folder", "ParentFolder",
		}),
		DesiredRecordTypes: nullable.NewNullableWithValue([]string{"Note", protectedNoteRecordType, "Folder"}),
		Reverse:            nullable.NewNullableWithValue(true),
		SyncToken:          nil, AdditionalProperties: nil,
	}
	if request.Cursor != "" {
		zone.SyncToken.Set(request.Cursor)
	}

	data, response, err := sdk.web.NotesChanges(ctx, boundary, cloudkit.CKZoneChangesRequest{
		Zones:                []cloudkit.CKZoneChangesZoneReq{zone},
		ResultsLimit:         nullable.NewNullableWithValue(int64(100)),
		AdditionalProperties: nil,
	})
	if err != nil {
		return nil, adaptFailure(operation, err)
	}

	page := &NotesPage{Notes: []NoteSummary{}, Folders: []NoteFolder{}, NextCursor: "", Metadata: publicMetadata(response)}
	if data.Zones == nil || len(*data.Zones) != 1 {
		return nil, personalReadFailure(operation, InvalidResponse, page.Metadata, errNotesZoneCount)
	}

	found := (*data.Zones)[0]
	if found.ZoneID.ZoneName != notesZoneName || found.Records == nil {
		return nil, personalReadFailure(operation, InvalidResponse, page.Metadata, errNotesZoneShape)
	}

	if more, _ := found.MoreComing.Get(); more {
		if found.SyncToken == "" || found.SyncToken == request.Cursor {
			return nil, personalReadFailure(operation, InvalidResponse, page.Metadata, errNotesCursor)
		}

		page.NextCursor = found.SyncToken
	}

	for _, item := range *found.Records {
		decoded, err := webtransport.DecodeReminderEventRecord(item)
		if err == nil {
			err = appendNoteRecord(page, decoded)
		}

		if err != nil {
			return nil, personalReadFailure(operation, InvalidResponse, page.Metadata, err)
		}
	}

	return page, nil
}

func appendNoteRecord(page *NotesPage, item *webtransport.ReminderEventRecord) error {
	if item.Failure != nil {
		return errNotesRecord
	}

	record := item.Record
	if record == nil || noteDeleted(record) {
		return nil
	}

	switch record.RecordType {
	case "Note", protectedNoteRecordType:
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

		page.Folders = append(page.Folders, NoteFolder{
			ID: record.RecordName, ParentID: noteParent(record, "ParentFolder"), Title: title,
		})
	}

	return nil
}

// GetNote fetches a single record by ID and decodes its plain-text body.
func (sdk *SDK) GetNote(ctx context.Context, auth AuthContext, noteID string) (*Note, error) {
	const operation = "GetNote"
	if noteID == "" {
		return nil, newClientError(operation, Configuration, 0, nil, nil, errNoteID)
	}

	boundary, err := accountRequestContext(auth)
	if err != nil {
		return nil, newClientError(operation, Configuration, 0, nil, nil, err)
	}

	boundary.Origin = auth.NotesServiceURL

	data, response, err := sdk.web.NotesLookup(ctx, boundary, cloudkit.CKLookupRequest{
		ZoneID: cloudkit.CKZoneIDReq{
			ZoneName: notesZoneName, ZoneType: nil, OwnerRecordName: nil, AdditionalProperties: nil,
		},
		Records:     []cloudkit.CKLookupDescriptor{{RecordName: noteID, AdditionalProperties: nil}},
		DesiredKeys: nil, AdditionalProperties: nil,
	})
	if err != nil {
		return nil, adaptFailure(operation, err)
	}

	metadata := publicMetadata(response)
	if len(data.Records) != 1 {
		return nil, personalReadFailure(operation, InvalidResponse, metadata, errNoteLookupShape)
	}

	item, err := webtransport.DecodeReminderLookupRecord(data.Records[0])
	if err != nil {
		return nil, personalReadFailure(operation, InvalidResponse, metadata, err)
	}

	record := item.Record
	if record == nil || record.RecordType == protectedNoteRecordType || noteDeleted(record) {
		return nil, personalReadFailure(operation, Unavailable, metadata, errNoteUnavailable)
	}

	if record.RecordName != noteID || record.RecordType != "Note" {
		return nil, personalReadFailure(operation, InvalidResponse, metadata, errNoteLookupMismatch)
	}

	summary, err := noteSummary(record)
	if err != nil {
		return nil, personalReadFailure(operation, InvalidResponse, metadata, err)
	}

	content, err := noteFieldBytes(record, "TextDataEncrypted")
	if err != nil {
		return nil, personalReadFailure(operation, InvalidResponse, metadata, err)
	}

	if len(content) == 0 {
		return nil, personalReadFailure(operation, Unavailable, metadata, errNoteBodyUnavailable)
	}

	body, err := decodeNoteBody(content)
	if err != nil {
		return nil, personalReadFailure(operation, InvalidResponse, metadata, err)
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
	parent, err := record.Parent.Get()
	if err == nil && parent.RecordName != "" {
		return parent.RecordName
	}

	parent = cloudkit.CKParent{RecordName: "", AdditionalProperties: nil}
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
		return "", errNoteMetadataEncoding
	}

	return string(value), nil
}

func noteFieldBytes(record *cloudkit.CKRecord, name string) ([]byte, error) {
	raw := noteField(record, name)
	if len(raw) == 0 {
		return nil, nil
	}

	var value string

	err := json.Unmarshal(raw, &value)
	if err != nil {
		return nil, fmt.Errorf("decode note field: %w", err)
	}

	decoded, err := base64.StdEncoding.DecodeString(value)
	if err != nil {
		return nil, fmt.Errorf("decode note field bytes: %w", err)
	}

	return decoded, nil
}
