package sightkit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const canonicalWriteValueHeader = "Dispatch-Canonical-Write-Value"

const StoredWriteRecipients = wirekit.StoredSuccessorValue + "write recipients"

type WriteRecipientFields struct {
	Recipients *model.WriteRecipients `json:"write_recipients,omitempty"`
}

type WriteEmptyResponse struct {
	Value                *struct{} `json:"value"`
	WriteRecipientFields `dispatch:"private"`
}

type WriteValueResponse struct {
	Value                any `json:"value"`
	WriteRecipientFields `dispatch:"private"`
}

type WriteEventCapture struct {
	// Seen is which of a write's events the caller of ctx may know of, read on q.
	Seen     func(ctx context.Context, q store.Queryer, ids []int64) ([]int64, error) `json:"-" dispatch:"private"`
	mu       sync.Mutex
	Ids      []int64 `json:"-" dispatch:"private"`
	apart    []int64
	closed   bool
	Complete bool `json:"-" dispatch:"private"`
}

func (capture *WriteEventCapture) Observe(id int64) {
	capture.mu.Lock()
	defer capture.mu.Unlock()
	if capture.closed {
		return
	}
	if !slices.Contains(capture.Ids, id) {
		capture.Ids = append(capture.Ids, id)
	}
}

func (capture *WriteEventCapture) Finish() []int64 {
	capture.mu.Lock()
	defer capture.mu.Unlock()
	capture.closed = true
	return capture.Ids
}

// Appended is whom a write names before its transaction ends: the events that it observed and that tx appended, and
// nobody yet. named holds each of those events, and kept, which the key keeps, those that the caller of ctx sees. An
// event that the transaction has not stored yet has no id, and is refused.
func (capture *WriteEventCapture) Appended(ctx context.Context, tx pgx.Tx, appended []model.Event) (kept, named *model.WriteRecipients, err error) {
	if named, err = capture.appended(appended); err != nil {
		return nil, nil, err
	}
	seen, err := capture.Seen(ctx, tx, named.EventIDs)
	if err != nil {
		return nil, nil, fmt.Errorf("read which of a write's events its caller sees: %w", err)
	}
	return &model.WriteRecipients{Known: named.Known, Items: named.Items, EventIDs: seen}, named, nil
}

func (capture *WriteEventCapture) appended(appended []model.Event) (*model.WriteRecipients, error) {
	capture.mu.Lock()
	defer capture.mu.Unlock()
	ids := append([]int64{}, capture.Ids...)
	for _, event := range appended {
		if event.ID == 0 {
			return nil, fmt.Errorf("the answer of a write names its event %s before the event is stored", event.Type)
		}
		if !capture.closed && !slices.Contains(ids, event.ID) {
			ids = append(ids, event.ID)
		}
	}
	return &model.WriteRecipients{Known: capture.Complete, Items: []model.WriteRecipient{}, EventIDs: ids}, nil
}

func (capture *WriteEventCapture) observed() (ids, apart []int64, complete bool) {
	capture.mu.Lock()
	defer capture.mu.Unlock()
	return slices.Clone(capture.Ids), slices.Clone(capture.apart), capture.Complete
}

// LeaveOut says that the answer of the write of ctx leaves out events that the write stored.
func LeaveOut(ctx context.Context, events ...model.Event) {
	capture, _ := ctx.Value(WriteCaptureKey{}).(*WriteEventCapture)
	if capture == nil {
		return
	}
	capture.mu.Lock()
	defer capture.mu.Unlock()
	for _, event := range events {
		capture.apart = append(capture.apart, event.ID)
	}
}

type WriteCaptureKey struct{}

func (capture *WriteEventCapture) MarkPartial() {
	capture.mu.Lock()
	defer capture.mu.Unlock()
	capture.Complete = false
}

func WithholdWriteRecipients(ctx context.Context) {
	if capture, ok := ctx.Value(WriteCaptureKey{}).(*WriteEventCapture); ok {
		capture.withhold()
	}
}

func (capture *WriteEventCapture) withhold() {
	capture.mu.Lock()
	defer capture.mu.Unlock()
	capture.Ids, capture.closed, capture.Complete = nil, true, false
}

func WantsWriteRecipients(r *http.Request) bool {
	for _, value := range r.Header.Values("Prefer") {
		for _, preference := range strings.Split(value, ",") {
			if strings.TrimSpace(preference) == routing.RecipientPreference {
				return true
			}
		}
	}
	return false
}

type RecipientJSON struct {
	Body       json.RawMessage        `json:"-" dispatch:"private"`
	Recipients *model.WriteRecipients `json:"-" dispatch:"private"`
}

func (answer RecipientJSON) MarshalJSON() ([]byte, error) {
	encoded, err := json.Marshal(answer.Recipients)
	if err != nil {
		return nil, err
	}
	key := `"write_recipients":`
	if len(answer.Body) > 2 {
		key = "," + key
	}
	return slices.Concat(answer.Body[:len(answer.Body)-1], []byte(key), encoded, []byte("}")), nil
}

const (
	WriteRecipientsWait = time.Second
	WriteSubjectsAtOnce = 8
)

func StartedOnce(ctx context.Context, limit time.Duration) (start func() context.Context, end func()) {
	cancel := context.CancelFunc(func() {})
	start = sync.OnceValue(func() context.Context {
		var limited context.Context
		limited, cancel = context.WithTimeout(ctx, limit)
		return limited
	})
	return start, func() { cancel() }
}

type GatheredRecipient struct {
	model.WriteRecipient
	Addressed bool `json:"-" dispatch:"private"`
}

var InboxRecipientPersonQuery = `select a.person from ` + askrows.Judged(askrows.ID, askrows.Person, askrows.Open, askrows.IssueOpen) + ` a
	where a.id = $1 and a.open and a.issue_open`

var InboxRecipientVisibleQuery = `select exists (select 1 from ` +
	askrows.Seen("$3", askrows.ID, askrows.ProjectKey, askrows.Person, askrows.Open, askrows.IssueOpen) + ` a
	where a.id = $2 and a.open and a.issue_open and ($1 = '' or a.project_key = $1) and a.person = $4
	  and ($5::boolean or not exists (
		select 1 from user_threads t where t.login = $4 and t.thread_id = a.id and t.muted
	  )))`

func MergeWriteVary(header http.Header, lines []string) {
	var members []string
	for _, group := range [2][]string{header.Values("Vary"), lines} {
		for _, line := range group {
			for member := range strings.SplitSeq(line, ",") {
				member = strings.TrimSpace(member)
				if member != "" && !slices.ContainsFunc(members, func(existing string) bool {
					return strings.EqualFold(existing, member)
				}) {
					members = append(members, member)
				}
			}
		}
	}
	if len(members) > 0 {
		header.Set("Vary", strings.Join(members, ", "))
	}
}

// ServiceDescRel is the relation of the link that names the document of the API that a request calls.
const ServiceDescRel = `; rel="service-desc"`

// CopyAnswerHeaders puts the headers of an answer on the one in hand. The link to the document stays
// the one of the request in hand, because a kept answer may come from the write's other address.
func CopyAnswerHeaders(to, answer http.Header) {
	for key, values := range answer {
		switch {
		case strings.EqualFold(key, canonicalWriteValueHeader), key == StoredWriteRecipients:
		case strings.EqualFold(key, "Vary"):
			MergeWriteVary(to, values)
		case key == "Link":
			isOther := func(link string) bool { return !strings.HasSuffix(link, ServiceDescRel) }
			links := slices.DeleteFunc(slices.Clone(to.Values(key)), isOther)
			to.Del(key)
			for _, link := range values {
				if isOther(link) {
					links = append(links, link)
				}
			}
			for _, link := range links {
				to.Add(key, link)
			}
		default:
			to[key] = values
		}
	}
	to.Del(canonicalWriteValueHeader)
}

func DeliverWriteAnswer(w http.ResponseWriter, r *http.Request, status int, headers http.Header, body []byte, recipients *model.WriteRecipients) error {
	CopyAnswerHeaders(w.Header(), headers)
	nonObject := status >= 200 && status < 300 &&
		(status == http.StatusNoContent || recipients != nil || bytes.HasPrefix(bytes.TrimSpace(body), []byte("[")))
	if nonObject {
		MergeWriteVary(w.Header(), []string{"Prefer"})
		w.Header().Del("Preference-Applied")
		if WantsWriteRecipients(r) {
			if recipients == nil {
				recipients = &model.WriteRecipients{Items: []model.WriteRecipient{}, EventIDs: []int64{}}
			}
			value := json.RawMessage(body)
			if status == http.StatusNoContent {
				status, value = http.StatusOK, json.RawMessage("null")
			}
			encoded, err := json.Marshal(WriteValueResponse{Value: value, WriteRecipientFields: WriteRecipientFields{Recipients: recipients}})
			if err != nil {
				return err
			}
			body = append(encoded, '\n')
			w.Header().Set("Content-Type", "application/json")
			w.Header().Del("Content-Length")
			w.Header().Set("Preference-Applied", routing.RecipientPreference)
		}
	}
	w.WriteHeader(status)
	if status == http.StatusNoContent {
		return nil
	}
	_, err := w.Write(body)
	return err
}

func TopLevelMember(body []byte, name string) (start, end int, found bool) {
	decoder := json.NewDecoder(bytes.NewReader(body))
	if open, err := decoder.Token(); err != nil || open != json.Delim('{') {
		return 0, 0, false
	}
	var value json.RawMessage
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil || decoder.Decode(&value) != nil {
			return 0, 0, false
		}
		if key == name {
			offset := int(decoder.InputOffset())
			return offset - len(value), offset, true
		}
	}
	return 0, 0, false
}

// WithProtectedProjects is frame, a delivery that holds an event, with what protected says in that event
// (access.ProtectedProjects.AddTo). A frame of an item that nothing protects stays as it is.
func WithProtectedProjects(frame []byte, protected access.ProtectedProjects) ([]byte, error) {
	if !protected.Protects() {
		return frame, nil
	}
	start, end, found := TopLevelMember(frame, "event")
	if !found {
		return nil, errors.New("name the projects that protect a delivery: its frame holds no event")
	}
	return slices.Concat(frame[:start], []byte(protected.AddTo(string(frame[start:end]))), frame[end:]), nil
}

func MergeWriteRecipientAttempts(existing, incoming []model.WriteRecipientAttempt) []model.WriteRecipientAttempt {
	for _, next := range incoming {
		index := slices.IndexFunc(existing, func(prior model.WriteRecipientAttempt) bool {
			return prior.ItemID == next.ItemID && prior.Target == next.Target && prior.Attempt == next.Attempt
		})
		if index >= 0 {
			existing[index] = next
		} else {
			existing = append(existing, next)
		}
	}
	return existing
}
