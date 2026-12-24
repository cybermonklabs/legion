package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/agenttoken"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/session"
)

const deliveryPreparePath = "/v1/delivery/prepare"

const (
	deliveryBrokerURLEnvVar       = "ENVOY_DELIVERY_BROKER_URL"
	deliveryBrokerTokenFileEnvVar = "ENVOY_DELIVERY_BROKER_ACCOUNT_TOKEN_FILE"
)

var errDeliveryNotVerified = errors.New("no delivery registration matches the verified credential")
var errDeliveryBrokerUnavailable = errors.New("the delivery registration authority is unavailable")
var errDeliveryDatabaseUnavailable = errors.Join(errDeliveryBrokerUnavailable, errors.New("broker replied HTTP 503 DATABASE_UNAVAILABLE"))
var errDeliveryBindingNotCurrent = errors.New("the broker does not prove that delivery binding current")
var errDeliveryAdmissionClosed = errors.New("public delivery admission is closed")

type deliveryBroker struct {
	origin         string
	account        ciphertoken.Account
	publisherToken ciphertoken.Account
	http           *http.Client
	sessions       *session.SessionRegistry
}

func newDeliveryBroker(origin string, account ciphertoken.Account) *deliveryBroker {
	return &deliveryBroker{
		origin: strings.TrimRight(origin, "/"), account: account,
		http: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}
}

func resolveDeliveryBroker(getenv func(string) string, edge bool, shared listenerBrokerConfig) (*deliveryBroker, error) {
	origin := strings.TrimSpace(getenv(deliveryBrokerURLEnvVar))
	file := strings.TrimSpace(getenv(deliveryBrokerTokenFileEnvVar))
	if !edge {
		if origin != "" || file != "" {
			return nil, errors.New(deliveryBrokerURLEnvVar + " and " + deliveryBrokerTokenFileEnvVar + " are for edge listeners only")
		}
		if !shared.configured() {
			return nil, nil
		}
		return newDeliveryBroker(shared.BrokerURL, shared.account()), nil
	}

	privacyOrigin := strings.TrimSpace(getenv(deliveryPrivacyURLEnvVar))
	privacyFile := strings.TrimSpace(getenv(deliveryPrivacyTokenFileEnvVar))
	if origin == "" && file == "" && privacyOrigin == "" && privacyFile == "" {
		return nil, nil
	}
	natsFile := strings.TrimSpace(getenv(bus.ServiceTokenFileEnvVar))
	if origin == "" || file == "" || privacyOrigin == "" || privacyFile == "" || natsFile == "" {
		return nil, errors.New("edge registered delivery requires " + deliveryBrokerURLEnvVar + ", " + deliveryBrokerTokenFileEnvVar + ", " +
			deliveryPrivacyURLEnvVar + ", " + deliveryPrivacyTokenFileEnvVar + ", and " + bus.ServiceTokenFileEnvVar)
	}
	brokerPath, privacyPath, natsPath := filepath.Clean(file), filepath.Clean(privacyFile), filepath.Clean(natsFile)
	if brokerPath == privacyPath || brokerPath == natsPath || privacyPath == natsPath {
		return nil, errors.New("edge registered delivery requires separate broker, Dispatch privacy, and NATS token files")
	}
	parsed, err := url.Parse(origin)
	if err != nil || parsed.Hostname() == "" || parsed.User != nil || strings.ContainsAny(origin, "?#") ||
		(parsed.EscapedPath() != "" && parsed.EscapedPath() != "/") ||
		(parsed.Scheme != "https" && !(parsed.Scheme == "http" && isLoopbackHost(parsed.Hostname()))) {
		return nil, errors.New(deliveryBrokerURLEnvVar + " must be a bare HTTPS origin (HTTP is allowed on loopback)")
	}
	return newDeliveryBroker(origin, ciphertoken.NewAccountToken(deliveryBrokerTokenFileEnvVar, file)), nil
}

func (b *deliveryBroker) request(ctx context.Context, input oauthwire.DeliveryRegistrationRequest) (oauthwire.DeliveryRegistration, error) {
	var result oauthwire.DeliveryRegistration
	publisher := input.Operation == "activate" || input.Operation == "serve"
	if err := b.postDelivery(ctx, "/v1/internal/delivery/registrations", input, &result, publisher); err != nil {
		return result, err
	}
	if !bus.SubjectToken(result.Session) || (input.Session != "" && result.Session != input.Session) ||
		!deliveryUUID(result.ID) || !deliveryUUID(result.BindingID) ||
		(input.ID != "" && input.ID != result.ID) || result.Subject != bus.RegistrationDeliverySubject(result.ID) ||
		(input.Operation != "close" && input.Operation != "retired" && !result.ExpiresAt.After(time.Now())) {
		return oauthwire.DeliveryRegistration{}, errDeliveryBrokerUnavailable
	}
	return result, nil
}

func (b *deliveryBroker) current(ctx context.Context, session, generation string) (oauthwire.DeliveryCurrent, error) {
	var answer oauthwire.DeliveryCurrent
	input := struct {
		Session string `json:"session"`
		ID      string `json:"session_binding_id"`
	}{session, generation}
	if err := b.post(ctx, "/v1/internal/delivery/current", input, &answer); err != nil {
		return answer, err
	}
	if answer.Session != session || !deliveryUUID(answer.BindingID) || (generation != "" && generation != answer.BindingID) ||
		(answer.Kind != "person" && answer.Kind != "non_person") {
		return oauthwire.DeliveryCurrent{}, errDeliveryBrokerUnavailable
	}
	for _, r := range answer.Registrations {
		if !r.Active || r.Session != session || r.BindingID != answer.BindingID || !deliveryUUID(r.ID) ||
			r.Subject != bus.RegistrationDeliverySubject(r.ID) {
			return oauthwire.DeliveryCurrent{}, errDeliveryBrokerUnavailable
		}
	}
	return answer, nil
}

func (b *deliveryBroker) admission(ctx context.Context, input oauthwire.DeliveryAdmissionRequest) (oauthwire.DeliveryAdmission, error) {
	var result oauthwire.DeliveryAdmission
	err := b.postDelivery(ctx, "/v1/internal/delivery/admission", input, &result, input.Operation != "close")
	return result, err
}

func (b *deliveryBroker) post(ctx context.Context, path string, input, result any) error {
	return b.postDelivery(ctx, path, input, result, false)
}

func (b *deliveryBroker) postDelivery(ctx context.Context, path string, input, result any, publisher bool) error {
	if b == nil {
		return errDeliveryBrokerUnavailable
	}
	admission, isAdmission := input.(oauthwire.DeliveryAdmissionRequest)
	observe := publisher && isAdmission && admission.Operation == "open"
	note := func(phase string) {
		if observe {
			log.Print("fixture publisher admission: ", phase)
		}
	}
	note("started")
	outcome := func(phase string, err error) {
		if err != nil {
			note(phase + " failed")
		} else {
			note(phase + " succeeded")
		}
	}
	if observe {
		ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
			DNSDone:           func(info httptrace.DNSDoneInfo) { outcome("DNS", info.Err) },
			ConnectDone:       func(_, _ string, err error) { outcome("connect", err) },
			TLSHandshakeStart: func() { note("TLS started") },
			TLSHandshakeDone:  func(_ tls.ConnectionState, err error) { outcome("TLS", err) },
			WroteRequest:      func(info httptrace.WroteRequestInfo) { outcome("write", info.Err) },
		})
	}
	bound := 4 * time.Second
	if path == "/v1/internal/delivery/current" || path == "/v1/internal/delivery/addresses" || path == "/v1/internal/delivery/registrations" {
		bound = oauthwire.DeliveryCurrentCallTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, bound)
	defer cancel()
	account, err := b.account.Read()
	if err != nil {
		note("HTTP credential read failed")
		return errDeliveryBrokerUnavailable
	}
	body, err := json.Marshal(input)
	if err != nil {
		return errDeliveryBrokerUnavailable
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, b.origin+path, bytes.NewReader(body))
	if err != nil {
		return errDeliveryBrokerUnavailable
	}
	r.Header.Set("Authorization", "Bearer "+account)
	if publisher {
		token, err := b.publisherToken.Read()
		if err != nil {
			note("NATS credential read failed")
			return errDeliveryBrokerUnavailable
		}
		r.Header.Set(oauthwire.DeliveryPublisherNATSTokenHeader, token)
	}
	r.Header.Set("Content-Type", "application/json")
	note("request constructed")
	response, err := b.http.Do(r)
	if err != nil {
		note("request returned no response")
		return errDeliveryBrokerUnavailable
	}
	if observe {
		log.Printf("fixture publisher admission: HTTP response %d", response.StatusCode)
	}
	defer response.Body.Close()
	readCode := func() string {
		var refusal struct {
			Code string `json:"code"`
		}
		if json.NewDecoder(io.LimitReader(response.Body, 4096)).Decode(&refusal) != nil {
			return ""
		}
		return refusal.Code
	}
	switch response.StatusCode {
	case http.StatusForbidden:
		return errDeliveryNotVerified
	case http.StatusNotFound:
		// An unavailable prerequisite or wrong route can also give 404. Only the actual
		// authority's typed refusal proves that the named generation is not current.
		if readCode() == "DELIVERY_PROOF_NOT_CURRENT" {
			return errDeliveryBindingNotCurrent
		}
	case http.StatusServiceUnavailable:
		if readCode() == "DATABASE_UNAVAILABLE" {
			return errDeliveryDatabaseUnavailable
		}
	case http.StatusConflict:
		return errDeliveryAdmissionClosed
	case http.StatusOK:
		if json.NewDecoder(io.LimitReader(response.Body, 1<<18)).Decode(result) == nil {
			return nil
		}
	}
	return errDeliveryBrokerUnavailable
}

func deliveryUUID(value string) bool {
	parsed, err := uuid.Parse(value)
	return err == nil && parsed != uuid.Nil && parsed.String() == value
}

func edgeDeliveryCredential(id string, caller agenttoken.Caller) *oauthwire.DeliveryCredential {
	return &oauthwire.DeliveryCredential{Session: id, Person: caller.Owner, Projects: caller.Projects,
		EdgeTokenID: caller.TokenID, ExpiresAt: agenttoken.AnswerEnds(caller.AskedAt)}
}

func deliveryRequest(r *http.Request, id, registration, operation string) (oauthwire.DeliveryRegistrationRequest, bool) {
	request := oauthwire.DeliveryRegistrationRequest{Session: id, ID: registration, Operation: operation}
	if caller, edge := agentCallerOf(r); edge {
		request.Edge = edgeDeliveryCredential(id, caller)
		return request, true
	}
	if caller, ok := brokerCaller(r); ok && caller.Session == id {
		request.Token, _ = strings.CutPrefix(r.Header.Get("Authorization"), "DPoP ")
		return request, request.Token != ""
	}
	return request, false
}

func prepareDeliveryHandler(d *listenerDeps, machine string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		var body struct {
			Session string `json:"session_id"`
			ID      string `json:"registration_id,omitempty"`
		}
		if !decodeAPIBody(w, r, &body) {
			return
		}
		if !bus.SubjectToken(body.Session) || isTaskSubagentAddress(body.Session) || (body.ID != "" && !deliveryUUID(body.ID)) {
			writeJSONError(w, http.StatusBadRequest, "name an exact session and optional registration ID")
			return
		}
		op := "prepare"
		if body.ID != "" {
			op = "check"
		}
		input, proved := deliveryRequest(r, body.Session, body.ID, op)
		if !proved {
			writeDeliveryBrokerError(w, errDeliveryNotVerified)
			return
		}
		if d.deliveryBroker == nil {
			writeDeliveryBrokerError(w, errDeliveryBrokerUnavailable)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
		defer cancel()
		var revision uint64
		if input.Edge != nil {
			caller, _ := agentCallerOf(r)
			if body.ID != "" {
				if err := reconfirmEdgeBinding(ctx, d.sessions, body.Session, caller); err != nil {
					writeSocketBindingError(w, err)
					return
				}
			} else {
				var refusal *edgeRefusal
				var err error
				revision, refusal, err = d.bindEdgeRegistration(ctx, r, body.Session, machine, "")
				if refusal != nil || err != nil {
					d.releaseEdgeBinding(ctx, body.Session, revision, true)
					if refusal != nil {
						refusal.write(w)
					} else {
						writeSocketBindingError(w, err)
					}
					return
				}
			}
		}
		registration, err := d.deliveryBroker.request(ctx, input)
		if err != nil {
			d.releaseEdgeBinding(ctx, body.Session, revision, true)
			writeDeliveryBrokerError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, registration)
	}
}

func (d *listenerDeps) closeDelivery(w http.ResponseWriter, r *http.Request, sessionID string) {
	id := r.URL.Query().Get("registration_id")
	input, proved := deliveryRequest(r, sessionID, id, "close")
	if !proved || !deliveryUUID(id) {
		writeDeliveryBrokerError(w, errDeliveryNotVerified)
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), oauthwire.DeliveryCurrentCallTimeout)
	defer cancel()
	if _, err := d.deliveryBroker.request(ctx, input); err != nil {
		writeDeliveryBrokerError(w, err)
		return
	}
	d.registeredDelivery.mu.Lock()
	if run := d.registeredDelivery.running[id]; run != nil {
		run.cancel(context.Canceled)
	}
	d.registeredDelivery.mu.Unlock()
	w.WriteHeader(http.StatusOK)
}

func writeDeliveryBrokerError(w http.ResponseWriter, err error) {
	if errors.Is(err, errDeliveryNotVerified) {
		writeJSONError(w, http.StatusForbidden, errDeliveryNotVerified.Error(), "registration_id")
		return
	}
	writeJSONError(w, http.StatusServiceUnavailable, errDeliveryBrokerUnavailable.Error())
}
