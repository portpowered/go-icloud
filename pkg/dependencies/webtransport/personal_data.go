package webtransport

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"

	"github.com/portpowered/go-icloud/pkg/dependencymodels/calendar"
	"github.com/portpowered/go-icloud/pkg/dependencymodels/cloudkit"
)

var (
	errCalendarCollectionsShape = errors.New("calendar collection array missing")
	errCalendarEventsShape      = errors.New("calendar event array missing")
)

const notesDatabase = "/database/1/com.apple.notes/production/private"

func (client *Client) personalData(
	ctx context.Context, auth RequestContext, method, path string,
	query url.Values, payload, result any,
) (*BytesResponse, error) {
	err := validateOrigin(auth.Origin)
	if err != nil {
		return nil, failure(Configuration, err, nil, nil)
	}

	var body []byte

	if payload != nil {
		var err error

		body, err = json.Marshal(payload)
		if err != nil {
			return nil, failure(Configuration, err, nil, nil)
		}
	}

	request, err := http.NewRequestWithContext(ctx, method, auth.Origin+path, bytes.NewReader(body))
	if err != nil {
		return nil, failure(Configuration, err, nil, nil)
	}

	request.Header = callerHeaders(auth.Headers)

	request.URL.RawQuery = orderedAccountQuery(auth.Params)

	if len(query) > 0 {
		request.URL.RawQuery += "&" + query.Encode()
	}

	if payload != nil {
		request.Header.Set("Content-Type", "application/json")
	}

	response, err := client.readPrepared(request, successfulContent, auth.Cookies)
	if err != nil {
		return nil, err
	}

	err = json.Unmarshal(response.Body, result)
	if err != nil {
		return nil, responseFailure(Decode, err, response)
	}

	return response, nil
}

// CalendarCollections reads the calendars exposed by the account.
func (client *Client) CalendarCollections(
	ctx context.Context, auth RequestContext,
) ([]calendar.CalendarCollection, *BytesResponse, error) {
	var data calendar.CalendarCollections

	response, err := client.personalData(ctx, auth, http.MethodGet, "/ca/allcollections", nil, nil, &data)
	if err == nil && data.Collection == nil {
		err = responseFailure(Decode, errCalendarCollectionsShape, response)
	}

	return data.Collection, response, err
}

// CalendarEvents reads events for an inclusive date range in the selected time zone.
func (client *Client) CalendarEvents(
	ctx context.Context, auth RequestContext, start, end, zone string,
) ([]calendar.CalendarEvent, *BytesResponse, error) {
	query := url.Values{"startDate": {start}, "endDate": {end}, "usertz": {zone}, "lang": {"en-us"}}

	var data calendar.CalendarEvents

	response, err := client.personalData(ctx, auth, http.MethodGet, "/ca/events", query, nil, &data)
	if err == nil && data.Event == nil {
		err = responseFailure(Decode, errCalendarEventsShape, response)
	}

	return data.Event, response, err
}

// NotesChanges reads one page from the private Notes zone.
func (client *Client) NotesChanges(
	ctx context.Context, auth RequestContext, input cloudkit.CKZoneChangesRequest,
) (cloudkit.CKZoneChangesResponse, *BytesResponse, error) {
	var data cloudkit.CKZoneChangesResponse

	response, err := client.personalData(ctx, auth, http.MethodPost, notesDatabase+"/changes/zone", nil, input, &data)

	return data, response, err
}

// NotesLookup fetches an exact record from the private Notes zone.
func (client *Client) NotesLookup(
	ctx context.Context, auth RequestContext, input cloudkit.CKLookupRequest,
) (cloudkit.CKLookupResponse, *BytesResponse, error) {
	var data cloudkit.CKLookupResponse

	response, err := client.personalData(ctx, auth, http.MethodPost, notesDatabase+"/records/lookup", nil, input, &data)

	return data, response, err
}
