package messaging

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

const (
	StepTypeMessagingSend     = "step.messaging_send"
	PluginFamilyMessagingCore = "workflow-plugin-messaging-core"
	RequiredConfigChannel     = "channel"

	// MaxNotificationEventBytes bounds one JSON record; the stream and
	// record-count limits bound aggregate memory before returning any events.
	MaxNotificationEventBytes  = 10 * 1024 * 1024
	MaxNotificationEventsBytes = 32 * 1024 * 1024
	MaxNotificationEvents      = 10000
)

type MessagingSendInput struct {
	Channel  string `json:"channel,omitempty"`
	Text     string `json:"text"`
	Provider string `json:"provider,omitempty"`
}

type NotificationEvent struct {
	Section   string                `json:"section"`
	Key       string                `json:"key"`
	Value     string                `json:"value,omitempty"`
	Author    string                `json:"author,omitempty"`
	Revision  int64                 `json:"revision,omitempty"`
	Timestamp string                `json:"timestamp,omitempty"`
	Messaging NotificationMessaging `json:"messaging"`
	Workflow  *NotificationWorkflow `json:"workflow,omitempty"`
}

type NotificationMessaging struct {
	Text string `json:"text"`
}

type NotificationWorkflow struct {
	StepType       string                     `json:"stepType"`
	PluginFamily   string                     `json:"pluginFamily"`
	Input          NotificationWorkflowInput  `json:"input"`
	RequiredConfig []string                   `json:"requiredConfig,omitempty"`
	Metadata       NotificationWorkflowSource `json:"metadata,omitempty"`
}

type NotificationWorkflowInput struct {
	Text string `json:"text"`
}

type NotificationWorkflowSource struct {
	Section string `json:"section,omitempty"`
	Key     string `json:"key,omitempty"`
}

// notificationObject checks only known fields, retaining unknown metadata for
// forward compatibility. Go's usual case-insensitive and duplicate-field
// decoding would otherwise silently overwrite the selected message text or
// its declared workflow identity.
func notificationObject(data json.RawMessage, fields []string, visit func(string, json.RawMessage) bool) bool {
	dec := json.NewDecoder(bytes.NewReader(data))
	token, err := dec.Token()
	if err != nil || token != json.Delim('{') {
		return false
	}
	seen := make(map[string]bool, len(fields))
	for dec.More() {
		token, err = dec.Token()
		key, ok := token.(string)
		if err != nil || !ok {
			return false
		}
		var value json.RawMessage
		if dec.Decode(&value) != nil {
			return false
		}
		for _, field := range fields {
			if strings.EqualFold(key, field) {
				if key != field || seen[field] || (visit != nil && !visit(field, value)) {
					return false
				}
				seen[field] = true
				break
			}
		}
	}
	token, err = dec.Token()
	if err != nil || token != json.Delim('}') {
		return false
	}
	_, err = dec.Token()
	return err == io.EOF
}

func notificationEventFields(data []byte) bool {
	return notificationObject(data, []string{"section", "key", "value", "author", "revision", "timestamp", "messaging", "workflow"}, func(field string, value json.RawMessage) bool {
		// Preserve the prior treatment of optional null nested objects;
		// projection still requires usable text and a caller-owned channel.
		if bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return true
		}
		switch field {
		case "messaging":
			return notificationObject(value, []string{"text"}, nil)
		case "workflow":
			return notificationObject(value, []string{"stepType", "pluginFamily", "input", "requiredConfig", "metadata"}, func(key string, raw json.RawMessage) bool {
				if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
					return true
				}
				switch key {
				case "input":
					return notificationObject(raw, []string{"text"}, nil)
				case "metadata":
					return notificationObject(raw, []string{"section", "key"}, nil)
				}
				return true
			})
		}
		return true
	})
}

func ParseNotificationEvent(data []byte) (NotificationEvent, error) {
	var event NotificationEvent
	if len(data) > MaxNotificationEventBytes {
		return event, fmt.Errorf("notification-event size limit exceeded")
	}
	if !notificationEventFields(data) || json.Unmarshal(data, &event) != nil {
		return NotificationEvent{}, fmt.Errorf("invalid notification-event JSON object")
	}
	return event, nil
}

// A Reader owns its cancellation/deadline behavior. Refuse persistent
// zero-progress reads rather than spinning, and propagate actual read errors.
type notificationProgressReader struct {
	reader     io.Reader
	emptyReads int
}

func (r *notificationProgressReader) Read(p []byte) (int, error) {
	n, err := r.reader.Read(p)
	if n == 0 && err == nil {
		r.emptyReads++
		if r.emptyReads >= 100 {
			return 0, io.ErrNoProgress
		}
	} else {
		r.emptyReads = 0
	}
	return n, err
}

// Keep the caller's cancellation/read cause discoverable via errors.Is,
// without rendering arbitrary reader-provided material in the diagnostic.
type notificationReadError struct{ cause error }

func (e notificationReadError) Error() string { return "read notification-events failed" }
func (e notificationReadError) Unwrap() error { return e.cause }

func ParseNotificationEvents(r io.Reader) ([]NotificationEvent, error) {
	data, err := io.ReadAll(io.LimitReader(&notificationProgressReader{reader: r}, MaxNotificationEventsBytes+1))
	if err != nil {
		return nil, notificationReadError{cause: err}
	}
	if len(data) > MaxNotificationEventsBytes {
		return nil, fmt.Errorf("notification-events size limit exceeded")
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil, nil
	}
	events := make([]NotificationEvent, 0)
	if trimmed[0] == '[' {
		dec := json.NewDecoder(bytes.NewReader(trimmed))
		if token, err := dec.Token(); err != nil || token != json.Delim('[') {
			return nil, fmt.Errorf("invalid notification-event array")
		}
		for dec.More() {
			if len(events) >= MaxNotificationEvents {
				return nil, fmt.Errorf("notification-events count limit exceeded")
			}
			var raw json.RawMessage
			if err := dec.Decode(&raw); err != nil {
				return nil, fmt.Errorf("invalid notification-event array record %d", len(events)+1)
			}
			event, err := ParseNotificationEvent(raw)
			if err != nil {
				return nil, fmt.Errorf("notification-event array record %d: %w", len(events)+1, err)
			}
			events = append(events, event)
		}
		if token, err := dec.Token(); err != nil || token != json.Delim(']') {
			return nil, fmt.Errorf("invalid notification-event array")
		}
		if _, err := dec.Token(); err != io.EOF {
			return nil, fmt.Errorf("invalid notification-event array")
		}
		return events, nil
	}

	scanner := bufio.NewScanner(bytes.NewReader(data))
	// Allow the record delimiter in addition to the record bytes.
	scanner.Buffer(make([]byte, 0, 64*1024), MaxNotificationEventBytes+2)
	line := 0
	for scanner.Scan() {
		line++
		if len(scanner.Bytes()) > MaxNotificationEventBytes {
			return nil, fmt.Errorf("notification-event line %d size limit exceeded", line)
		}
		raw := strings.TrimSpace(scanner.Text())
		if raw == "" {
			continue
		}
		if len(events) >= MaxNotificationEvents {
			return nil, fmt.Errorf("notification-events count limit exceeded")
		}
		event, err := ParseNotificationEvent([]byte(raw))
		if err != nil {
			return nil, fmt.Errorf("parse notification-event line %d: %w", line, err)
		}
		events = append(events, event)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("scan notification-events: %w", err)
	}
	return events, nil
}

func ProjectNotificationEventToMessagingSend(event NotificationEvent, channel string) (MessagingSendInput, error) {
	channel = strings.TrimSpace(channel)
	if channel == "" {
		return MessagingSendInput{}, fmt.Errorf("messaging send channel is required")
	}
	text := strings.TrimSpace(event.Messaging.Text)
	if event.Workflow != nil &&
		event.Workflow.StepType == StepTypeMessagingSend &&
		event.Workflow.PluginFamily == PluginFamilyMessagingCore {
		if workflowText := strings.TrimSpace(event.Workflow.Input.Text); workflowText != "" {
			text = workflowText
		}
	}
	if text == "" {
		return MessagingSendInput{}, fmt.Errorf("notification-event missing messaging.text")
	}
	return MessagingSendInput{
		Channel: channel,
		Text:    text,
	}, nil
}
