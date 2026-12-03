package icloud

import (
	"context"
	"encoding/json"
	"errors"
	"time"
	_ "time/tzdata" // Keep IANA zone data available when the host has no zoneinfo.
)

var (
	errCalendarIdentity = errors.New("calendar identity is missing")
	errCalendarRange    = errors.New("calendar range must cover 1 to 31 days")
	errCalendarTimeZone = errors.New("invalid calendar time zone")
	errCalendarEvent    = errors.New("invalid calendar event identity or dates")
)

const maximumCalendarRangeDays = 31
const calendarDateComponents = 6

// CalendarReader provides stateless access to the calendars in an authenticated account.
type CalendarReader interface {
	ListCalendars(ctx context.Context, auth AuthContext) (*CalendarList, error)
	ListCalendarEvents(ctx context.Context, request CalendarEventsRequest) (*CalendarEventList, error)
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
	const operation = "ListCalendars"

	boundary, err := accountRequestContext(auth)
	if err != nil {
		return nil, newClientError(operation, Configuration, 0, nil, nil, err)
	}

	boundary.Origin = auth.CalendarServiceURL

	items, response, err := sdk.web.CalendarCollections(ctx, boundary)
	if err != nil {
		return nil, adaptFailure(operation, err)
	}

	result := &CalendarList{Calendars: make([]Calendar, 0, len(items)), Metadata: publicMetadata(response)}

	for _, item := range items {
		if item.ID == "" {
			return nil, personalReadFailure(operation, InvalidResponse, result.Metadata, errCalendarIdentity)
		}

		result.Calendars = append(result.Calendars, Calendar{ID: item.ID, Title: item.Title})
	}

	return result, nil
}

// ListCalendarEvents reads summary events for a maximum of 31 calendar days.
func (sdk *SDK) ListCalendarEvents(ctx context.Context, request CalendarEventsRequest) (*CalendarEventList, error) {
	const operation = "ListCalendarEvents"

	start, startErr := time.Parse(time.DateOnly, request.StartDate)

	end, endErr := time.Parse(time.DateOnly, request.EndDate)

	if startErr != nil || endErr != nil || end.Before(start) ||
		end.After(start.AddDate(0, 0, maximumCalendarRangeDays-1)) {
		return nil, newClientError(operation, Configuration, 0, nil, nil, errCalendarRange)
	}

	if request.TimeZone == "" {
		request.TimeZone = "UTC"
	}

	zone, err := time.LoadLocation(request.TimeZone)
	if err != nil || request.TimeZone == "Local" {
		return nil, newClientError(operation, Configuration, 0, nil, nil, errCalendarTimeZone)
	}

	boundary, err := accountRequestContext(request.Auth)
	if err != nil {
		return nil, newClientError(operation, Configuration, 0, nil, nil, err)
	}

	boundary.Origin = request.Auth.CalendarServiceURL

	items, response, err := sdk.web.CalendarEvents(ctx, boundary, request.StartDate, request.EndDate, request.TimeZone)
	if err != nil {
		return nil, adaptFailure(operation, err)
	}

	result := &CalendarEventList{Events: make([]CalendarEvent, 0, len(items)), Metadata: publicMetadata(response)}

	for _, item := range items {
		if request.CalendarID != "" && request.CalendarID != item.CalendarID {
			continue
		}

		eventZone, dateZone := zone, time.UTC

		if item.TimeZone != nil && *item.TimeZone != "" {
			location, zoneErr := time.LoadLocation(*item.TimeZone)
			if zoneErr == nil && *item.TimeZone != "Local" {
				eventZone = location
			}
		}

		if item.AllDay {
			dateZone = eventZone
		}

		eventStart, startOK := calendarDate(item.StartDate, dateZone)

		eventEnd, endOK := calendarDate(item.EndDate, dateZone)

		if item.ID == "" || item.CalendarID == "" || !startOK || !endOK || eventEnd.Before(eventStart) {
			return nil, personalReadFailure(operation, InvalidResponse, result.Metadata, errCalendarEvent)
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
	if len(raw) < calendarDateComponents {
		return time.Time{}, false
	}

	var parts [calendarDateComponents]int
	for index := 1; index < len(parts); index++ {
		err := json.Unmarshal(raw[index], &parts[index])
		if err != nil || string(raw[index]) == "null" {
			return time.Time{}, false
		}
	}

	if parts[1] < 1 || parts[1] > 9999 || parts[4] < 0 || parts[4] > 23 || parts[5] < 0 || parts[5] > 59 {
		return time.Time{}, false
	}

	date := time.Date(parts[1], time.Month(parts[2]), parts[3], parts[4], parts[5], 0, 0, zone)

	return date, date.Year() == parts[1] && int(date.Month()) == parts[2] && date.Day() == parts[3]
}

func personalReadFailure(operation string, kind ErrorKind, metadata ResponseMetadata, cause error) *ClientError {
	failure := newClientError(operation, kind, metadata.StatusCode, nil, metadata.Headers, cause)
	failure.cookieScopeURL = metadata.CookieScopeURL

	return failure
}
