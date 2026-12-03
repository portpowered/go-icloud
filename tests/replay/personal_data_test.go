package replay_test

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/portpowered/go-icloud/pkg/icloud"
	"github.com/portpowered/go-icloud/tests/replay"
	"google.golang.org/protobuf/encoding/protowire"
)

const personalOrigin = "https://personal.example.invalid"
const personalAccount = "synthetic-account"
const personalClient = "synthetic-client"
const personalCalendarTimeZone = "America/Los_Angeles"
const personalStartDate = "2026-11-01"
const personalEndDate = "2026-11-02"
const personalContentType = "content-type"
const notesZonePath = "/database/1/com.apple.notes/production/private/changes/zone"
const notesLookupPath = "/database/1/com.apple.notes/production/private/records/lookup"

func TestCalendarReadsReplay(t *testing.T) {
	t.Parallel()

	exchanges := []replay.Exchange{
		personalExchange(
			http.MethodGet, "/ca/allcollections", nil, "", 200,
			`{"Collection":[{"guid":"work","title":"Work"}]}`,
		),
		personalExchange(http.MethodGet, "/ca/events", []replay.Pair{
			{"endDate", personalEndDate}, {"lang", "en-us"},
			{"startDate", personalStartDate}, {"usertz", personalCalendarTimeZone},
		}, "", 200, `{"Event":[
			{"guid":"timed","pGuid":"work","startDate":["20261101",2026,11,1,10,0],
"endDate":[20261101,2026,11,1,11,0],
"tz":"America/Los_Angeles","title":"Call","allDay":false},
			{"guid":"day","pGuid":"work","startDate":[20261101,2026,11,1,0,0],
"endDate":[20261102,2026,11,2,0,0],
"tz":"America/Los_Angeles","title":"Trip","allDay":true},
			{"guid":"other","pGuid":"home","startDate":[20261101,2026,11,1,10,0],
"endDate":[20261101,2026,11,1,11,0],"title":"Other"}
		]}`),
	}
	client, auth := personalReplay(t, exchanges)

	calendars, err := client.ListCalendars(t.Context(), auth)
	if err != nil || len(calendars.Calendars) != 1 || calendars.Calendars[0].ID != "work" {
		t.Fatalf("calendar listing: %v, %v", calendars, err)
	}

	result, err := client.ListCalendarEvents(t.Context(), icloud.CalendarEventsRequest{
		Auth: auth, StartDate: personalStartDate, EndDate: personalEndDate, TimeZone: personalCalendarTimeZone,
		CalendarID: "work",
	})
	if err != nil || len(result.Events) != 2 {
		t.Fatalf("event listing: %v, %v", result, err)
	}

	if event := result.Events[0]; event.Start.Format(time.RFC3339) != "2026-11-01T02:00:00-08:00" {
		t.Fatalf("timed event: %s", event.Start)
	}

	event := result.Events[1]
	if !event.AllDay || event.Start.Format(time.DateOnly) != personalStartDate ||
		event.End.Format(time.DateOnly) != personalEndDate {
		t.Fatalf("all-day event: %s to %s", event.Start, event.End)
	}
}

func TestNotesReadsReplay(t *testing.T) {
	t.Parallel()

	page := `{"resultsLimit":100,"zones":[{"desiredKeys":` +
		`["TitleEncrypted","SnippetEncrypted","Deleted","Folder","ParentFolder"],` +
		`"desiredRecordTypes":["Note","PasswordProtectedNote","Folder"],"reverse":true,` +
		`"zoneID":{"zoneName":"Notes","zoneType":"REGULAR_CUSTOM_ZONE"}}]}`
	note := `{"recordName":"n1","recordType":"Note","parent":{"recordName":"f1"},"fields":{` +
		`"TitleEncrypted":{"type":"ENCRYPTED_BYTES","value":"V29yaw=="},` +
		`"SnippetEncrypted":{"type":"ENCRYPTED_BYTES","value":"VGV4dA=="}}}`
	folder := `{"recordName":"f1","recordType":"Folder","fields":{` +
		`"TitleEncrypted":{"type":"ENCRYPTED_BYTES","value":"Rg=="}}}`
	lookup := `{"records":[{"recordName":"n1","recordType":"Note","fields":{` +
		`"TextDataEncrypted":{"type":"ENCRYPTED_BYTES","value":"` + personalNoteBody(t, "Body text") + `"}}}]}`
	nextPage := strings.Replace(page, `"reverse":true`, `"reverse":true,"syncToken":"cursor"`, 1)
	exchanges := []replay.Exchange{
		personalExchange(http.MethodPost, notesZonePath, nil, page, 200,
			`{"zones":[{"zoneID":{"zoneName":"Notes"},"syncToken":"cursor","moreComing":true,"records":[`+note+`]}]}`),
		personalExchange(http.MethodPost, notesZonePath, nil, nextPage, 200,
			`{"zones":[{"zoneID":{"zoneName":"Notes"},"syncToken":"end","moreComing":false,"records":[`+folder+`]}]}`),
		personalExchange(http.MethodPost, notesLookupPath, nil,
			`{"records":[{"recordName":"n1"}],"zoneID":{"zoneName":"Notes"}}`, 200, lookup),
	}
	client, auth := personalReplay(t, exchanges)

	first, err := client.ListNotesPage(t.Context(), icloud.NotesPageRequest{Auth: auth, Cursor: ""})
	if err != nil || len(first.Notes) != 1 || first.Notes[0].FolderID != "f1" || first.NextCursor != "cursor" {
		t.Fatalf("first Notes page: %v, %v", first, err)
	}

	second, err := client.ListNotesPage(t.Context(), icloud.NotesPageRequest{Auth: auth, Cursor: first.NextCursor})
	if err != nil || len(second.Folders) != 1 || second.Folders[0].ID != "f1" || second.NextCursor != "" {
		t.Fatalf("second Notes page: %v, %v", second, err)
	}

	found, err := client.GetNote(t.Context(), auth, "n1")
	if err != nil || found.Body != "Body text" {
		t.Fatalf("note lookup: %v, %v", found, err)
	}
}

func TestCalendarReadsReplayProviderError(t *testing.T) {
	t.Parallel()

	client, auth := personalReplay(t, []replay.Exchange{
		personalExchange(http.MethodGet, "/ca/allcollections", nil, "", 429, `{}`),
	})
	_, err := client.ListCalendars(t.Context(), auth)

	var failure *icloud.ClientError

	if !errors.As(err, &failure) || failure.Kind() != icloud.RateLimited {
		t.Fatalf("expected rate limit, got %v", err)
	}
}

func personalReplay(t *testing.T, exchanges []replay.Exchange) (*icloud.SDK, icloud.AuthContext) {
	t.Helper()

	transport, err := replay.NewHTTPTransport(exchanges)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		err := transport.AssertConsumed()
		if err != nil {
			t.Error(err)
		}
	})

	client, err := icloud.New(icloud.WithHTTPTransport(transport))
	if err != nil {
		t.Fatal(err)
	}

	auth := new(icloud.AuthContext)
	auth.AccountID = personalAccount
	auth.ClientID = personalClient
	auth.CalendarServiceURL = personalOrigin
	auth.NotesServiceURL = personalOrigin
	auth.Headers = []icloud.Header{{Name: "Accept", Value: replayExpectedJSONMedia}}

	return client, *auth
}

func personalExchange(
	method, path string, query []replay.Pair, body string, status int, response string,
) replay.Exchange {
	headers := []replay.Pair{{"accept", replayExpectedJSONMedia}}
	if body != "" {
		headers = append(headers, replay.Pair{personalContentType, replayExpectedJSONMedia})
	}

	return replay.Exchange{
		Request: replay.Request{Method: method, Origin: personalOrigin, Path: path,
			Query:   append([]replay.Pair{{"clientId", personalClient}, {"dsid", personalAccount}}, query...),
			Headers: headers, Body: personalEntity(body),
		},
		Response: &replay.Response{
			Status: status, Headers: []replay.Pair{{personalContentType, replayExpectedJSONMedia}},
			Body: personalEntity(response), BodyRepresentation: "",
		},
		Error: "",
	}
}

func personalEntity(body string) replay.Entity {
	return replay.Entity{
		Encoding: "base64", Value: json.RawMessage("\"" + base64.StdEncoding.EncodeToString([]byte(body)) + "\""),
		Matchers: nil, ContentTypePattern: "", Parts: nil,
	}
}

func personalNoteBody(t *testing.T, text string) string {
	t.Helper()

	field := func(number protowire.Number, value []byte) []byte {
		return protowire.AppendBytes(protowire.AppendTag(nil, number, protowire.BytesType), value)
	}

	var output bytes.Buffer

	writer := gzip.NewWriter(&output)

	_, err := writer.Write(field(2, field(3, field(2, []byte(text)))))
	if err != nil {
		t.Fatal(err)
	}

	err = writer.Close()
	if err != nil {
		t.Fatal(err)
	}

	return base64.StdEncoding.EncodeToString(output.Bytes())
}
