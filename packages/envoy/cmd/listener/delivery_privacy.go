package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
)

const listenerPrivacyStore = "envoy-listener"

const (
	deliveryPrivacyURLEnvVar       = "ENVOY_DELIVERY_PRIVACY_URL"
	deliveryPrivacyTokenFileEnvVar = "ENVOY_DELIVERY_PRIVACY_ACCOUNT_TOKEN_FILE"
)

var errDeliveryVisibilityUnknown = errors.New("the original frame's project visibility is not proved")

type listenerPrivacy struct {
	origin    string
	account   ciphertoken.Account
	http      *http.Client
	broker    *deliveryBroker
	publisher string
}

func listenerDeliveryPrivacy(getenv func(string) string, broker *deliveryBroker) (*listenerPrivacy, error) {
	origin := strings.TrimSpace(getenv(deliveryPrivacyURLEnvVar))
	file := strings.TrimSpace(getenv(deliveryPrivacyTokenFileEnvVar))
	if origin == "" && file == "" {
		return nil, nil
	}
	natsFile := strings.TrimSpace(getenv(bus.ServiceTokenFileEnvVar))
	parsed, err := url.Parse(origin)
	if err != nil || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" ||
		(parsed.Path != "" && parsed.Path != "/") ||
		(parsed.Scheme != "https" && !(parsed.Scheme == "http" && isLoopbackHost(parsed.Hostname()))) ||
		file == "" || broker == nil || natsFile == "" {
		return nil, errors.New("registered delivery requires the broker, ENVOY_DELIVERY_PRIVACY_URL, ENVOY_DELIVERY_PRIVACY_ACCOUNT_TOKEN_FILE, and NATS_SERVICE_TOKEN_FILE")
	}
	broker.publisherToken = ciphertoken.NewAccountToken(bus.ServiceTokenFileEnvVar, natsFile)
	return &listenerPrivacy{
		origin: strings.TrimRight(origin, "/"), account: ciphertoken.NewAccountToken(deliveryPrivacyTokenFileEnvVar, file),
		http: broker.http, broker: broker,
	}, nil
}

func (p *listenerPrivacy) open(ctx context.Context) error {
	if p.publisher != "" {
		return errDeliveryAdmissionClosed
	}
	answer, err := p.broker.admission(ctx, oauthwire.DeliveryAdmissionRequest{Operation: "open"})
	if err != nil {
		return err
	}
	if !answer.Ready || !deliveryUUID(answer.Publisher) {
		return errDeliveryAdmissionClosed
	}
	p.publisher = answer.Publisher
	return nil
}

// These keys are discovery hints only. An omitted key never affirms a project's visibility.
func (p *listenerPrivacy) observeProjectKeys(ctx context.Context, keys []string) {
	for _, project := range keys {
		state, err := p.lookup(ctx, project)
		if err == nil && state.State == "preparing" {
			_ = p.observePreparation(ctx, project, *state.Revision)
		}
	}
}

type deliveryPrivacyState struct {
	Project  string `json:"project"`
	State    string `json:"state"`
	Revision *int64 `json:"revision"`
}

func (p *listenerPrivacy) lookup(ctx context.Context, project string) (deliveryPrivacyState, error) {
	var state deliveryPrivacyState
	if err := p.dispatch(ctx, http.MethodGet, project, nil, &state); err != nil {
		return state, err
	}
	if state.Project != project || state.Revision == nil || *state.Revision < 0 ||
		(state.State != "public" && state.State != "preparing" && state.State != "private") ||
		(state.State == "preparing" && *state.Revision == 0) {
		return deliveryPrivacyState{}, errDeliveryVisibilityUnknown
	}
	return state, nil
}

// observePreparation records the cutoff before checking for pending promises, then sends
// Dispatch's own acknowledgement for that exact revision only if the fleet can no longer
// admit a frame using older public proof and holds no unresolved send for the project.
func (p *listenerPrivacy) observePreparation(ctx context.Context, project string, revision int64) error {
	answer, err := p.broker.admission(ctx, oauthwire.DeliveryAdmissionRequest{Operation: "close", Project: project, Revision: revision})
	if err != nil {
		return err
	}
	if !answer.Ready {
		return errDeliveryAdmissionClosed
	}
	input := struct {
		Revision int64  `json:"revision"`
		Held     string `json:"held"`
	}{revision, "held"}
	var acknowledged struct {
		Project  string `json:"project"`
		Revision int64  `json:"revision"`
		Store    string `json:"store"`
		Held     string `json:"held"`
	}
	if err := p.dispatch(ctx, http.MethodPut, project, input, &acknowledged); err != nil {
		return err
	}
	if acknowledged.Project != project || acknowledged.Revision != revision || acknowledged.Store != listenerPrivacyStore || acknowledged.Held != "held" {
		return errDeliveryVisibilityUnknown
	}
	return nil
}

func (p *listenerPrivacy) dispatch(ctx context.Context, method, project string, input, answer any) error {
	if p == nil || p.account == nil || project == "" {
		return errDeliveryVisibilityUnknown
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	account, err := p.account.Read()
	if err != nil {
		return errDeliveryVisibilityUnknown
	}
	var encoded []byte
	path := "/api/v2/projects/" + url.PathEscape(project) + "/privacy-state"
	if method == http.MethodPut {
		path += "/acks/" + listenerPrivacyStore
		encoded, err = json.Marshal(input)
		if err != nil {
			return errDeliveryVisibilityUnknown
		}
	}
	r, err := http.NewRequestWithContext(ctx, method, p.origin+path, bytes.NewReader(encoded))
	if err != nil {
		return errDeliveryVisibilityUnknown
	}
	r.Header.Set("Authorization", "Bearer "+account)
	r.Header.Set("Cache-Control", "no-cache")
	if method == http.MethodPut {
		r.Header.Set("Content-Type", "application/json")
	}
	response, err := p.http.Do(r)
	if err != nil {
		return errDeliveryVisibilityUnknown
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(response.Body, 4096)).Decode(answer) != nil {
		return errDeliveryVisibilityUnknown
	}
	return nil
}

// readVisibility describes the original frame, never an output notice or a cached projection.
// The all-public path has no dependency on the private address comparison.
func (p *listenerPrivacy) readVisibility(ctx context.Context, projects []string) (public map[string]int64, private []string, err error) {
	public = make(map[string]int64, len(projects))
	for _, project := range projects {
		state, err := p.lookup(ctx, project)
		if err != nil {
			return nil, nil, err
		}
		switch state.State {
		case "preparing":
			if err := p.observePreparation(ctx, project, *state.Revision); err != nil {
				return nil, nil, err
			}
			return nil, nil, errDeliveryAdmissionClosed
		case "public":
			public[project] = *state.Revision
		case "private":
			private = append(private, project)
		}
	}
	return public, private, nil
}

// beginPublic returns a write permit only for the attempt just inserted. A
// lost answer, or re-reading an unresolved attempt, cannot grant a permit.
func (p *listenerPrivacy) beginPublic(ctx context.Context, key oauthwire.DeliveryWriteKey, revisions map[string]int64) (string, error) {
	attempt := uuid.NewString()
	answer, err := p.broker.admission(ctx, oauthwire.DeliveryAdmissionRequest{
		Operation: "begin", Publisher: p.publisher, Promise: attempt, Write: &key, Public: revisions,
	})
	if err != nil {
		return "", err
	}
	switch answer.Disposition {
	case oauthwire.DeliveryAdmitted:
		if answer.Ready {
			return attempt, nil
		}
	case oauthwire.DeliveryPending:
		return "", errDeliveryAdmissionClosed
	case oauthwire.DeliveryAccepted, oauthwire.DeliveryFencedUnknown:
		return "", errDeliveryAttemptTerminal
	}
	return "", errDeliveryBrokerUnavailable
}

// settlePublic records a completed wire write or a refusal known to occur
// before any bytes could be written. Unknown writes remain pending.
func (p *listenerPrivacy) settlePublic(ctx context.Context, attempt string, state oauthwire.DeliveryDisposition) error {
	if attempt == "" {
		return nil
	}
	answer, err := p.broker.admission(ctx, oauthwire.DeliveryAdmissionRequest{
		Operation: "settle", Publisher: p.publisher, Promise: attempt, Disposition: state,
	})
	if err == nil && !answer.Ready {
		return errDeliveryBrokerUnavailable
	}
	return err
}
