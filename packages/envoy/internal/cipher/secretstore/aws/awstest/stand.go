package awstest

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager/types"
	"github.com/aws/smithy-go"
	smithytime "github.com/aws/smithy-go/time"

	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
)

// ReadOperation is one of the Secrets Manager operations ReadStand serves.
type ReadOperation string

const (
	ListSecrets    ReadOperation = "ListSecrets"
	DescribeSecret ReadOperation = "DescribeSecret"
	GetSecretValue ReadOperation = "GetSecretValue"
)

// ReadEvent records no headers, request bodies or provider values. Order is the
// event's position in this stand; Sequence identifies a request in arrival order.
// Phase is arrived, entered (answer frozen), released (gate wait ended), or
// completed (handler finished). Gated distinguishes a held entry from an ordinary
// request. Outcome is released, canceled, closed, written, or write-error where
// applicable. A written completion is not an acknowledgement by the HTTP client.
type ReadEvent struct {
	Order     uint64
	Sequence  uint64
	Operation ReadOperation
	Target    string
	Phase     string
	Gated     bool
	Status    int
	ErrorCode string
	Outcome   string
}

// ReadStand serves Local's read operations over AWS JSON 1.1 on an OS-selected
// loopback HTTP port. It models provider data, not broker policy. Separate stands
// may share a Local while keeping independent gates, sequences and events.
// Construct it with NewReadStand and always Close it. Use synthetic data only.
// Mutate provider state through Local's methods, not maps or timestamps already
// handed to Local. The underlying loopback service privately retains requests;
// ReadStand exposes only the value-free event stream, never that recorder.
type ReadStand struct {
	local   *Local
	service *proxyrulestest.Service

	mu       sync.Mutex
	sequence uint64
	gates    []*ReadGate
	events   []ReadEvent
	stopped  chan struct{}
	closed   bool
	close    sync.Once
	active   sync.WaitGroup
}

// ReadGate holds exactly the next matching HTTP request. The match is the exact
// SecretId sent for DescribeSecret/GetSecretValue (name and ARN are distinct), or
// the single name-filter prefix for ListSecrets; "" matches an unfiltered list.
// Gates for the same operation/target are claimed in arm order. A claimed gate
// never holds a later request. Release before entry disarms an unclaimed gate.
type ReadGate struct {
	stand     *ReadStand
	operation ReadOperation
	target    string
	sequence  uint64 // guarded, like entry and released, by stand.mu
	entry     ReadEvent
	entered   chan struct{}
	release   chan struct{}
	done      chan struct{}
	released  bool
}

// NewReadStand starts the listener. A nil Local is refused; the caller owns and
// may continue mutating a non-nil Local for the stand's entire lifetime.
func NewReadStand(local *Local) (*ReadStand, error) {
	if local == nil {
		return nil, errors.New("awstest.ReadStand needs a Local")
	}
	service, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Plain: true})
	if err != nil {
		return nil, err
	}
	s := &ReadStand{local: local, service: service, stopped: make(chan struct{})}
	service.AnswerWith(s.answer)
	return s, nil
}

// URL is the actual listener's endpoint, suitable for
// AWS_ENDPOINT_URL_SECRETS_MANAGER. It is valid until Close.
func (s *ReadStand) URL() string { return s.service.URL() }

// Arm installs a one-shot gate. It refuses unsupported operations and a closed
// stand. No provider answer is selected until an actual matching request arrives.
func (s *ReadStand) Arm(operation ReadOperation, target string) (*ReadGate, error) {
	switch operation {
	case ListSecrets, DescribeSecret, GetSecretValue:
	default:
		return nil, errors.New("awstest.ReadStand cannot gate that operation")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, net.ErrClosed
	}
	g := &ReadGate{stand: s, operation: operation, target: target,
		entered: make(chan struct{}), release: make(chan struct{}), done: make(chan struct{})}
	s.gates = append(s.gates, g)
	return g, nil
}

// WaitEntered acknowledges that the claimed request's complete response bytes,
// including a provider error, are frozen and no state/control mutex is held by
// its wait. The same entry can be read repeatedly. Disarm/shutdown before entry
// returns net.ErrClosed; canceling this wait does not cancel the SDK request.
func (g *ReadGate) WaitEntered(ctx context.Context) (ReadEvent, error) {
	select {
	case <-g.entered:
		return g.entry, nil
	default:
	}
	select {
	case <-g.entered:
		return g.entry, nil
	case <-g.release:
		return ReadEvent{}, net.ErrClosed
	case <-g.stand.stopped:
		return ReadEvent{}, net.ErrClosed
	case <-ctx.Done():
		return ReadEvent{}, ctx.Err()
	}
}

// Release is idempotent. A claimed request returns its frozen answer unless its
// client canceled or the stand closed. An unclaimed gate is removed immediately.
func (g *ReadGate) Release() {
	s := g.stand
	s.mu.Lock()
	defer s.mu.Unlock()
	g.releaseLocked()
}

func (g *ReadGate) releaseLocked() {
	if g.released {
		return
	}
	g.released = true
	close(g.release)
	if g.sequence == 0 {
		g.stand.gates = slices.DeleteFunc(g.stand.gates, func(p *ReadGate) bool { return p == g })
		close(g.done)
	}
}

// Done closes after the claimed handler records completed, or when an unclaimed
// gate is disarmed. It does not prove the SDK or a broker consumed the answer.
func (g *ReadGate) Done() <-chan struct{} { return g.done }

// Events returns a copy in causal event order. No event or value is dropped.
func (s *ReadStand) Events() []ReadEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.events)
}

// Close is idempotent, including concurrent calls. It stops listening, cancels
// gate waits, disarms unused gates and waits for all admitted handlers to finish.
func (s *ReadStand) Close() {
	s.close.Do(func() {
		s.mu.Lock()
		s.closed = true
		close(s.stopped)
		for len(s.gates) != 0 {
			s.gates[0].releaseLocked()
		}
		s.mu.Unlock()
		s.service.Close()
		s.active.Wait()
	})
}

func (s *ReadStand) recordLocked(event ReadEvent, phase, outcome string) ReadEvent {
	event.Order = uint64(len(s.events) + 1)
	event.Phase, event.Outcome = phase, outcome
	s.events = append(s.events, event)
	return event
}

func (s *ReadStand) answer(w http.ResponseWriter, r *http.Request, seen proxyrulestest.Request) bool {
	// The loopback service stores this same header map. Clear it after taking
	// the protocol fields: even its private recorder need not retain signatures.
	operation := ReadOperation(strings.TrimPrefix(seen.Header.Get("X-Amz-Target"), "secretsmanager."))
	validProtocol := seen.Method == http.MethodPost && seen.Path == "/" &&
		seen.Header.Get("Content-Type") == "application/x-amz-json-1.1" &&
		seen.Header.Get("X-Amz-Target") == "secretsmanager."+string(operation)
	clear(seen.Header)
	request, validRequest := readRequest(operation, seen.Body)
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		panic(http.ErrAbortHandler)
	}
	s.active.Add(1)
	s.sequence++
	event := ReadEvent{Sequence: s.sequence, Operation: operation, Target: request.target}
	var gate *ReadGate
	if validProtocol && validRequest {
		for i, g := range s.gates {
			if g.operation == operation && g.target == request.target {
				gate, g.sequence, event.Gated = g, event.Sequence, true
				s.gates = slices.Delete(s.gates, i, i+1)
				break
			}
		}
	}
	s.recordLocked(event, "arrived", "")
	s.mu.Unlock()
	defer s.active.Done()

	response := readError("InvalidParameterException", "the read stand does not model this request")
	if validProtocol && validRequest {
		response = s.freeze(r.Context(), operation, request)
	}
	event.Status, event.ErrorCode = response.status, response.code
	s.mu.Lock()
	entry := s.recordLocked(event, "entered", "")
	if gate != nil {
		gate.entry = entry
		close(gate.entered)
	}
	s.mu.Unlock()

	outcome := ""
	if gate != nil {
		select {
		case <-gate.release:
			outcome = "released"
		case <-r.Context().Done():
			outcome = "canceled"
		case <-s.stopped:
			outcome = "closed"
		}
	}
	// Cancellation/shutdown wins over a simultaneous manual release.
	select {
	case <-s.stopped:
		outcome = "closed"
	default:
		if r.Context().Err() != nil {
			outcome = "canceled"
		}
	}
	if gate != nil {
		s.mu.Lock()
		s.recordLocked(event, "released", outcome)
		s.mu.Unlock()
	}
	if outcome != "canceled" && outcome != "closed" {
		w.Header().Set("Content-Type", "application/x-amz-json-1.1")
		if response.code != "" {
			w.Header().Set("X-Amzn-ErrorType", response.code)
		}
		w.WriteHeader(response.status)
		_, err := w.Write(response.body)
		outcome = "written"
		if err != nil {
			outcome = "write-error"
		}
	}
	s.mu.Lock()
	s.recordLocked(event, "completed", outcome)
	if gate != nil {
		close(gate.done)
	}
	s.mu.Unlock()
	// A bare return would let net/http send an empty 200, which ListSecrets
	// accepts as an empty listing. Abort instead of inventing a successful read.
	if outcome == "canceled" || outcome == "closed" {
		panic(http.ErrAbortHandler)
	}
	return true
}

type readInput struct {
	target string
	list   secretsmanager.ListSecretsInput
}

// readRequest accepts the broker's read surface only: zero or one name prefix,
// planned deletion, and current-value reads by SecretId. Local returns one page;
// pagination, other filters, explicit versions and writes are not modeled.
func readRequest(operation ReadOperation, body string) (readInput, bool) {
	var request readInput
	var in any
	var list struct {
		Filters                []types.Filter
		IncludePlannedDeletion *bool
	}
	var secret struct{ SecretId *string }
	switch operation {
	case ListSecrets:
		in = &list
	case DescribeSecret, GetSecretValue:
		in = &secret
	default:
		return request, false
	}
	decoder := json.NewDecoder(strings.NewReader(body))
	decoder.DisallowUnknownFields()
	if decoder.Decode(in) != nil || decoder.Decode(new(any)) != io.EOF {
		return request, false
	}
	if operation != ListSecrets {
		request.target = aws.ToString(secret.SecretId)
		return request, request.target != ""
	}
	if len(list.Filters) > 1 {
		return request, false
	}
	if len(list.Filters) == 1 {
		filter := list.Filters[0]
		if filter.Key != types.FilterNameStringTypeName || len(filter.Values) != 1 {
			return request, false
		}
		request.target = filter.Values[0]
	}
	request.list = secretsmanager.ListSecretsInput{Filters: list.Filters, IncludePlannedDeletion: list.IncludePlannedDeletion}
	return request, true
}

type readResponse struct {
	status int
	code   string
	body   []byte
}

func readJSON(value any) readResponse {
	body, err := json.Marshal(value)
	if err != nil {
		return readError("InternalServiceError", "the read stand could not encode its answer")
	}
	return readResponse{status: http.StatusOK, body: body}
}

func readError(code, message string) readResponse {
	body, _ := json.Marshal(struct {
		Type    string `json:"__type"`
		Message string
	}{Type: code, Message: message})
	return readResponse{status: http.StatusBadRequest, code: code, body: body}
}

// freeze converts Local's typed answers to AWS wire members before any wait.
// In particular encoding/json on the SDK structs would encode time.Time as
// RFC3339, whereas AWS JSON uses numeric epoch seconds.
func (s *ReadStand) freeze(ctx context.Context, operation ReadOperation, request readInput) readResponse {
	var value any
	var err error
	switch operation {
	case ListSecrets:
		var out *secretsmanager.ListSecretsOutput
		out, err = s.local.ListSecrets(ctx, &request.list)
		if err == nil {
			entries := make([]map[string]any, 0, len(out.SecretList))
			for _, entry := range out.SecretList {
				wire := readMetadata(entry.Name, entry.ARN, entry.KmsKeyId, entry.Tags, entry.CreatedDate, entry.DeletedDate)
				wire["SecretVersionsToStages"] = entry.SecretVersionsToStages
				entries = append(entries, wire)
			}
			value = map[string]any{"SecretList": entries}
		}
	case DescribeSecret:
		var out *secretsmanager.DescribeSecretOutput
		out, err = s.local.DescribeSecret(ctx, &secretsmanager.DescribeSecretInput{SecretId: aws.String(request.target)})
		if err == nil {
			wire := readMetadata(out.Name, out.ARN, out.KmsKeyId, out.Tags, out.CreatedDate, out.DeletedDate)
			wire["VersionIdsToStages"] = out.VersionIdsToStages
			value = wire
		}
	case GetSecretValue:
		var out *secretsmanager.GetSecretValueOutput
		out, err = s.local.GetSecretValue(ctx, &secretsmanager.GetSecretValueInput{SecretId: aws.String(request.target)})
		if err == nil {
			value = map[string]any{"Name": out.Name, "ARN": out.ARN, "SecretString": out.SecretString}
		}
	}
	if err != nil {
		var api smithy.APIError
		if errors.As(err, &api) {
			return readError(api.ErrorCode(), api.ErrorMessage())
		}
		return readError("InternalServiceError", "the read stand could not read Local")
	}
	return readJSON(value)
}

func readMetadata(name, arn, key *string, tags []types.Tag, created, deleted *time.Time) map[string]any {
	wire := map[string]any{"Name": name, "ARN": arn, "Tags": tags}
	if key != nil {
		wire["KmsKeyId"] = key
	}
	if created != nil {
		wire["CreatedDate"] = smithytime.FormatEpochSeconds(*created)
	}
	if deleted != nil {
		wire["DeletedDate"] = smithytime.FormatEpochSeconds(*deleted)
	}
	return wire
}
