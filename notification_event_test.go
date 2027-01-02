package messaging

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestParseNotificationEventProjectsMessagingSend(t *testing.T) {
	event, err := ParseNotificationEvent([]byte(`{
		"section":"coordination",
		"key":"status",
		"value":"ready",
		"author":"agent",
		"revision":3,
		"timestamp":"2026-07-05T06:00:00Z",
		"messaging":{"text":"[coordination/status] ready"}
	}`))
	if err != nil {
		t.Fatalf("parse event: %v", err)
	}
	if event.Section != "coordination" || event.Messaging.Text != "[coordination/status] ready" {
		t.Fatalf("event = %#v", event)
	}

	input, err := ProjectNotificationEventToMessagingSend(event, "ops")
	if err != nil {
		t.Fatalf("project event: %v", err)
	}
	if input.Channel != "ops" || input.Text != "[coordination/status] ready" {
		t.Fatalf("input = %#v", input)
	}
}

func TestParseNotificationEventsJSONL(t *testing.T) {
	events, err := ParseNotificationEvents(strings.NewReader(`
{"section":"coordination","key":"status","messaging":{"text":"[coordination/status] ready"}}

{"section":"release","key":"gate","messaging":{"text":"[release/gate] green"}}
`))
	if err != nil {
		t.Fatalf("parse events: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("len(events) = %d", len(events))
	}
	if events[1].Messaging.Text != "[release/gate] green" {
		t.Fatalf("events[1] = %#v", events[1])
	}
}

func TestParseNotificationEventsJSONArray(t *testing.T) {
	events, err := ParseNotificationEvents(strings.NewReader(`[
		{"section":"coordination","key":"status","messaging":{"text":"[coordination/status] ready"}},
		{"section":"release","key":"gate","messaging":{"text":"[release/gate] green"}}
	]`))
	if err != nil {
		t.Fatalf("parse events: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("len(events) = %d", len(events))
	}
}

func TestProjectNotificationUsesWorkflowProjection(t *testing.T) {
	event, err := ParseNotificationEvent([]byte(`{
		"section":"coordination",
		"key":"handoff",
		"messaging":{"text":"fallback"},
		"workflow":{
			"stepType":"step.messaging_send",
			"pluginFamily":"workflow-plugin-messaging-core",
			"input":{"text":"workflow text"},
			"requiredConfig":["channel"],
			"metadata":{"section":"coordination","key":"handoff"}
		}
	}`))
	if err != nil {
		t.Fatalf("parse event: %v", err)
	}
	input, err := ProjectNotificationEventToMessagingSend(event, "triage")
	if err != nil {
		t.Fatalf("project event: %v", err)
	}
	if input.Text != "workflow text" || input.Channel != "triage" {
		t.Fatalf("input = %#v", input)
	}
}

func TestProjectNotificationRejectsMissingChannel(t *testing.T) {
	event := NotificationEvent{Messaging: NotificationMessaging{Text: "ready"}}
	if _, err := ProjectNotificationEventToMessagingSend(event, " "); err == nil {
		t.Fatal("expected missing channel error")
	}
}

func TestProjectNotificationIgnoresForeignWorkflowProjection(t *testing.T) {
	event := NotificationEvent{
		Messaging: NotificationMessaging{Text: "fallback"},
		Workflow: &NotificationWorkflow{
			StepType:     StepTypeMessagingSend,
			PluginFamily: "other-plugin",
			Input:        NotificationWorkflowInput{Text: "foreign text"},
		},
	}
	input, err := ProjectNotificationEventToMessagingSend(event, "ops")
	if err != nil {
		t.Fatalf("project event: %v", err)
	}
	if input.Text != "fallback" {
		t.Fatalf("input = %#v", input)
	}
}

func TestProjectNotificationRejectsMissingText(t *testing.T) {
	_, err := ProjectNotificationEventToMessagingSend(NotificationEvent{}, "ops")
	if err == nil {
		t.Fatal("expected missing messaging text error")
	}
}

const (
	testNotificationEventLimit = 10 * 1024 * 1024
	testNotificationBatchLimit = 32 * 1024 * 1024
	testNotificationCountLimit = 10000
)

type notificationCountingReader struct {
	r     io.Reader
	bytes int
}

func (r *notificationCountingReader) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	r.bytes += n
	return n, err
}

type notificationFiniteSpaces struct{ remaining int }

func (r *notificationFiniteSpaces) Read(p []byte) (int, error) {
	if r.remaining == 0 {
		return 0, io.EOF
	}
	n := min(len(p), r.remaining)
	for i := 0; i < n; i++ {
		p[i] = ' '
	}
	r.remaining -= n
	return n, nil
}

type notificationTerminalReader struct{ err error }

func (r notificationTerminalReader) Read([]byte) (int, error) { return 0, r.err }

type notificationZeroReader struct{ calls int }

func (r *notificationZeroReader) Read([]byte) (int, error) {
	r.calls++
	if r.calls > 101 {
		return 0, io.EOF
	}
	return 0, nil
}

func TestNotificationBoundedReaderAndCancellation(t *testing.T) {
	t.Run("exact-limit", func(t *testing.T) {
		r := &notificationCountingReader{r: &notificationFiniteSpaces{remaining: testNotificationBatchLimit}}
		events, err := ParseNotificationEvents(r)
		if err != nil || events != nil || r.bytes != testNotificationBatchLimit {
			t.Fatalf("exact limit: count=%d events=%d err=%v", r.bytes, len(events), err)
		}
	})
	t.Run("over-limit-no-extra-read", func(t *testing.T) {
		r := &notificationCountingReader{r: &notificationFiniteSpaces{remaining: testNotificationBatchLimit + 32}}
		events, err := ParseNotificationEvents(r)
		if err == nil || events != nil || r.bytes != testNotificationBatchLimit+1 {
			t.Fatalf("oversized: count=%d events=%d err=%v", r.bytes, len(events), err)
		}
	})
	for _, cause := range []error{context.Canceled, context.DeadlineExceeded, io.ErrUnexpectedEOF} {
		t.Run(cause.Error(), func(t *testing.T) {
			r := io.MultiReader(strings.NewReader("{\"messaging\":{\"text\":\"ready\"}}\n"), notificationTerminalReader{err: cause})
			events, err := ParseNotificationEvents(r)
			if !errors.Is(err, cause) || events != nil {
				t.Fatalf("partial reader accepted: count=%d err=%v", len(events), err)
			}
		})
	}
	t.Run("no-progress", func(t *testing.T) {
		r := &notificationZeroReader{}
		events, err := ParseNotificationEvents(r)
		if !errors.Is(err, io.ErrNoProgress) || events != nil || r.calls != 100 {
			t.Fatalf("no progress: calls=%d events=%d err=%v", r.calls, len(events), err)
		}
	})
}

func TestNotificationBoundedRecordsAndCount(t *testing.T) {
	// Valid JSON at exactly the record byte limit, no delimiter counted.
	prefix, suffix := "\x7b\"messaging\":{\"text\":\"", "\"}}"
	record := prefix + strings.Repeat("x", testNotificationEventLimit-len(prefix)-len(suffix)) + suffix
	if _, err := ParseNotificationEvent([]byte(record)); err != nil {
		t.Fatal(err)
	}
	tooLarge := record + " "
	if _, err := ParseNotificationEvent([]byte(tooLarge)); err == nil {
		t.Fatal("oversize single record accepted")
	}
	largeRecord := prefix + strings.Repeat("x", testNotificationEventLimit+1-len(prefix)-len(suffix)) + suffix
	for _, mode := range []string{"array", "jsonl"} {
		t.Run(mode, func(t *testing.T) {
			wrap := func(s string) string {
				if mode == "array" {
					return "[" + s + "]"
				}
				return s + "\n"
			}
			events, err := ParseNotificationEvents(strings.NewReader(wrap(record)))
			if err != nil || len(events) != 1 {
				t.Fatalf("exact record: count=%d err=%v", len(events), err)
			}
			events, err = ParseNotificationEvents(strings.NewReader(wrap(largeRecord)))
			if err == nil || events != nil {
				t.Fatalf("oversized record accepted: count=%d err=%v", len(events), err)
			}
			var batch string
			if mode == "array" {
				batch = "[" + strings.Repeat("{},", testNotificationCountLimit-1) + "{}]"
			} else {
				batch = strings.Repeat("{}\n", testNotificationCountLimit)
			}
			events, err = ParseNotificationEvents(strings.NewReader(batch))
			if err != nil || len(events) != testNotificationCountLimit {
				t.Fatalf("exact count: count=%d err=%v", len(events), err)
			}
			if mode == "array" {
				batch = strings.TrimSuffix(batch, "]") + ",{}]"
			} else {
				batch += "{}\n"
			}
			events, err = ParseNotificationEvents(strings.NewReader(batch))
			if err == nil || events != nil {
				t.Fatalf("record count accepted: count=%d err=%v", len(events), err)
			}
		})
	}
}

func TestNotificationRejectsAmbiguousJSON(t *testing.T) {
	for _, raw := range []string{
		`null`,
		`{"messaging":{"text":"first"},"messaging":{"text":"second"}}`,
		`{"Messaging":{"text":"first"}}`,
		`{"messaging":{"text":"first","TEXT":"second"}}`,
		`{"messaging":{"text":"first","t\u0065xt":"second"}}`,
		`{"workflow":{"stepType":"foreign","stepType":"step.messaging_send","pluginFamily":"workflow-plugin-messaging-core","input":{"text":"override"}}}`,
		`{"workflow":{"stepType":"step.messaging_send","PluginFamily":"workflow-plugin-messaging-core","input":{"text":"override"}}}`,
		`{"workflow":{"input":{"text":"old","text":"override"}}}`,
		`{"section":"first","section":"second"}`,
		`{"messaging":{"text":"ready"}} {"messaging":{"text":"second"}}`,
	} {
		event, err := ParseNotificationEvent([]byte(raw))
		if err == nil || event != (NotificationEvent{}) {
			t.Errorf("accepted ambiguous event: %q", raw)
		}
		for _, batch := range []string{
			"{\"messaging\":{\"text\":\"earlier\"}}\n" + raw + "\n",
			"[{\"messaging\":{\"text\":\"earlier\"}}," + raw + "]",
		} {
			events, err := ParseNotificationEvents(strings.NewReader(batch))
			if err == nil || events != nil {
				t.Errorf("accepted partial ambiguous batch: count=%d", len(events))
			}
		}
	}
}

func TestNotificationPreservesUnknownMetadataAndProjection(t *testing.T) {
	raw := `{"messaging":{"text":"fallback","provider_details":{"ID":"one","id":"two"}},"workflow":{"stepType":"step.messaging_send","pluginFamily":"workflow-plugin-messaging-core","input":{"text":"override"},"requiredConfig":["channel"],"metadata":{"section":"coordination","key":"release"}},"unknown":{"Text":"first","text":"second"}}`
	event, err := ParseNotificationEvent([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	input, err := ProjectNotificationEventToMessagingSend(event, "ops")
	if err != nil || input.Channel != "ops" || input.Text != "override" || input.Provider != "" {
		t.Fatalf("projection changed: %+v %v", input, err)
	}
	event, err = ParseNotificationEvent([]byte(`{"messaging":{"text":"fallback"},"workflow":null}`))
	if err != nil || event.Workflow != nil || event.Messaging.Text != "fallback" {
		t.Fatalf("optional null changed: %+v %v", event, err)
	}
}

func TestNotificationPhysicalLineLimitAndTrailingFraming(t *testing.T) {
	const record = `{"messaging":{"text":"ready"}}`
	// The first/last physical JSONL row cannot escape the row limit by
	// placing padding at the edges of the input.
	padding := strings.Repeat(" ", testNotificationEventLimit-len(record)+1)
	for _, raw := range []string{padding + record + "\n" + record, record + "\n" + record + padding, padding + record, record + padding} {
		events, err := ParseNotificationEvents(strings.NewReader(raw))
		if err == nil || events != nil {
			t.Fatalf("oversized physical line accepted: count=%d err=%v", len(events), err)
		}
	}
	// A legal exact-size padded record and CRLF boundary stay accepted.
	exact := padding[:len(padding)-1] + record
	events, err := ParseNotificationEvents(strings.NewReader(exact + "\r\n" + record + "\r\n"))
	if err != nil || len(events) != 2 {
		t.Fatalf("exact record/CRLF: count=%d err=%v", len(events), err)
	}
	// Blank streams retain their no-event behavior even if there is no
	// physical record to which the row limit applies.
	events, err = ParseNotificationEvents(strings.NewReader(strings.Repeat(" ", testNotificationEventLimit+1) + "\n"))
	if err != nil || events != nil {
		t.Fatalf("blank input changed: count=%d err=%v", len(events), err)
	}
	// An extra syntactically valid nested value is a framing violation,
	// even when a complete first record or array could otherwise succeed.
	trailing := "[" + strings.Repeat("{\"fixture\":[1,2,3]},", 50000) + "{}]"
	event, err := ParseNotificationEvent([]byte(record + trailing))
	if err == nil || event != (NotificationEvent{}) {
		t.Fatal("trailing value accepted")
	}
	events, err = ParseNotificationEvents(strings.NewReader("[" + record + "]" + trailing))
	if err == nil || events != nil {
		t.Fatal("trailing array value accepted")
	}
}

func TestNotificationReaderErrorDoesNotRenderPrivateMaterial(t *testing.T) {
	const canary = "fixture-private-reader-material"
	cause := errors.New(canary)
	events, err := ParseNotificationEvents(io.MultiReader(strings.NewReader("{\"messaging\":{\"text\":\"ready\"}}\n"), notificationTerminalReader{err: cause}))
	if events != nil || !errors.Is(err, cause) || strings.Contains(err.Error(), canary) {
		t.Fatalf("reader error custody failed: events=%d causePreserved=%t materialExposed=%t", len(events), errors.Is(err, cause), err != nil && strings.Contains(err.Error(), canary))
	}
}
