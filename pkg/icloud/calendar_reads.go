package icloud

import (
	"context"
	"encoding/json"
	"errors"
	"time"
	_ "time/tzdata"
)

// CalendarReader provides stateless access to the calendars in an authenticated account.
type CalendarReader interface {
	ListCalendars(context.Context, AuthContext) (*CalendarList, error)
	ListCalendarEvents(context.Context, CalendarEventsRequest) (*CalendarEventList, error)
}

var _ CalendarReader = (*SDK)(nil)

// Calendar identifies an account calendar.
type Calendar struct {
	ID    string
	Title string
}

// CalendarList contains calendars and the provider response metadata.
type CalendarList struct {
	Calendars []Calendar
	Metadata  ResponseMetadata
}

// CalendarEventsRequest selects an inclusive local calendar date range.
type CalendarEventsRequest struct {
	Auth       AuthContext
	StartDate  string
	EndDate    string
	TimeZone   string
	CalendarID string
}

// CalendarEvent contains the fields available in an event listing. The original
// date components preserve local dates for all-day events.
type CalendarEvent struct {
	ID          string
	CalendarID  string
	Title       string
	Description string
	Location    string
	TimeZone    string
	Start       time.Time
	End         time.Time
	AllDay      bool
}

// CalendarEventList contains events and the provider response metadata.
type CalendarEventList struct {
	Events   []CalendarEvent
	Metadata ResponseMetadata
}

// ListCalendars reports the calendars exposed by the account.
func (sdk *SDK) ListCalendars(ctx context.Context, auth AuthContext) (*CalendarList, error) {
	const op = "ListCalendars"
	boundary, err := accountRequestContext(auth)
	if err != nil {
		return nil, newClientError(op, Configuration, 0, nil, nil, err)
	}
	boundary.Origin = auth.CalendarServiceURL

	items, response, err := sdk.web.CalendarCollections(ctx, boundary)
	if err != nil {
		return nil, adaptFailure(op, err)
	}
	result := &CalendarList{Calendars: make([]Calendar, 0, len(items)), Metadata: publicMetadata(response)}
	for _, item := range items {
		if item.ID == "" {
			return nil, personalReadFailure(op, InvalidResponse, result.Metadata, errors.New("calendar identity is missing"))
		}
		result.Calendars = append(result.Calendars, Calendar{ID: item.ID, Title: item.Title})
	}
	return result, nil
}

// ListCalendarEvents reads summary events for a maximum of 31 calendar days.
func (sdk *SDK) ListCalendarEvents(ctx context.Context, request CalendarEventsRequest) (*CalendarEventList, error) {
	const op = "ListCalendarEvents"
	start, startErr := time.Parse(time.DateOnly, request.StartDate)
	end, endErr := time.Parse(time.DateOnly, request.EndDate)
	if startErr != nil || endErr != nil || end.Before(start) || end.After(start.AddDate(0, 0, 30)) {
		return nil, newClientError(op, Configuration, 0, nil, nil, errors.New("calendar range must cover 1 to 31 days"))
	}
	if request.TimeZone == "" {
		request.TimeZone = "UTC"
	}
	zone, err := time.LoadLocation(request.TimeZone)
	if err != nil || request.TimeZone == "Local" {
		return nil, newClientError(op, Configuration, 0, nil, nil, errors.New("invalid calendar time zone"))
	}

	boundary, err := accountRequestContext(request.Auth)
	if err != nil {
		return nil, newClientError(op, Configuration, 0, nil, nil, err)
	}
	boundary.Origin = request.Auth.CalendarServiceURL
	items, response, err := sdk.web.CalendarEvents(ctx, boundary, request.StartDate, request.EndDate, request.TimeZone)
	if err != nil {
		return nil, adaptFailure(op, err)
	}

	result := &CalendarEventList{Events: make([]CalendarEvent, 0, len(items)), Metadata: publicMetadata(response)}
	for _, item := range items {
		if request.CalendarID != "" && request.CalendarID != item.CalendarID {
			continue
		}
		eventZone, dateZone := zone, time.UTC
		if item.TimeZone != nil && *item.TimeZone != "" {
			if location, zoneErr := time.LoadLocation(*item.TimeZone); zoneErr == nil && *item.TimeZone != "Local" {
				eventZone = location
			}
		}
		if item.AllDay {
			dateZone = eventZone
		}
		eventStart, startOK := calendarDate(item.StartDate, dateZone)
		eventEnd, endOK := calendarDate(item.EndDate, dateZone)
		if item.ID == "" || item.CalendarID == "" || !startOK || !endOK || eventEnd.Before(eventStart) {
			return nil, personalReadFailure(op, InvalidResponse, result.Metadata, errors.New("invalid calendar event identity or dates"))
		}
		result.Events = append(result.Events, CalendarEvent{
			ID: item.ID, CalendarID: item.CalendarID, Title: item.Title, AllDay: item.AllDay,
			Start: eventStart.In(eventZone), End: eventEnd.In(eventZone), TimeZone: eventZone.String(),
			Location: driveString(item.Location), Description: driveString(item.Description),
		})
	}
	return result, nil
}

func calendarDate(raw []json.RawMessage, zone *time.Location) (time.Time, bool) {
	if len(raw) < 6 {
		return time.Time{}, false
	}
	var parts [6]int
	for index := 1; index < len(parts); index++ {
		if err := json.Unmarshal(raw[index], &parts[index]); err != nil || string(raw[index]) == "null" {
			return time.Time{}, false
		}
	}
	if parts[1] < 1 || parts[1] > 9999 || parts[4] < 0 || parts[4] > 23 || parts[5] < 0 || parts[5] > 59 {
		return time.Time{}, false
	}
	date := time.Date(parts[1], time.Month(parts[2]), parts[3], parts[4], parts[5], 0, 0, zone)
	return date, date.Year() == parts[1] && int(date.Month()) == parts[2] && date.Day() == parts[3]
}

func personalReadFailure(op string, kind ErrorKind, metadata ResponseMetadata, cause error) *ClientError {
	failure := newClientError(op, kind, metadata.StatusCode, nil, metadata.Headers, cause)
	failure.cookieScopeURL = metadata.CookieScopeURL
	return failure
}
