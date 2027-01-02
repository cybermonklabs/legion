package api

import (
	"context"
	"log/slog"
	"net/http"
	"regexp"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/ends"
	"github.com/sjawhar/envoy/internal/cipher/identity"
)

// NATSEnds is what the route that ends a pod or an account needs beside NATSHold, whose operator is its one
// caller. On is whether this broker cuts connections: where it does not, no sign-in and no route reads the
// ends either, so the route stores none. Account reads an account as a setting names it, with whether it is one that
// pods run as.
type NATSEnds struct {
	Store   ends.Store
	On      bool
	Account func(text string) (account identity.Account, ofPods bool, err error)
}

// natsEndBody is POST /v1/nats/ends' body, which names a pod or an account and not both.
type natsEndBody struct {
	// The uid of the pod that ends, as Kubernetes writes it: a UUID in lower case.
	PodUID string `json:"pod_uid,omitempty"`
	// The account whose tokens end: a Google service account as google:<email>, or an AWS role as its whole
	// ARN. Every task of the role then stays out until its token is newer than the end.
	Account string `json:"account,omitempty"`
	// Why the operator ends it.
	Reason string `json:"reason"`
}

// natsEnd is POST /v1/nats/ends' answer.
type natsEnd struct {
	// The pod that ended; absent for an account.
	PodUID string `json:"pod_uid,omitempty"`
	// The address of the account whose tokens ended; absent for a pod.
	Account string `json:"account,omitempty"`
	// From when the end counts, by the database's clock, RFC 3339 in UTC: for a pod its first end, and for an
	// account this one.
	EndedAt string `json:"ended_at"`
	// The number of this end among the connections to cut, which the log names with each one.
	Cut int64 `json:"cut"`
}

var kubernetesUID = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

// operatorActMessage and the fields beside it are what an operator's guide searches the log for.
const operatorActMessage = "login: an operator's act was stored"

const (
	readCallerEnd      = "read whether the caller's pod or account has ended"
	callerEndedMessage = "the operator has ended the pod that the caller's token names, or the tokens of its account up to this one: call from another pod, or with a token that was made since"
)

func (s *server) hasEnded(ctx context.Context, who identity.Caller) (bool, error) {
	if !s.deps.NATSEnds.On {
		return false, nil
	}
	return s.deps.NATSEnds.Store.IsEnded(ctx, who.Pod, who.Account.Address, who.IssuedAt)
}

func (s *server) admitOperator(w http.ResponseWriter, r *http.Request, who identity.Caller) (caller, bool) {
	ended, err := s.hasEnded(r.Context(), who)
	switch {
	case err != nil:
		writeUnavailable(w, "DATABASE_UNAVAILABLE", readCallerEnd, err)
	case ended:
		writeHoldRefusal(w, http.StatusForbidden, "service_ended", callerEndedMessage, nil)
	default:
		return caller{operator: who.Account.Address}, true
	}
	return caller{}, false
}

func (s *server) endNATSService(w http.ResponseWriter, r *http.Request, operator string) {
	var body natsEndBody
	if !readHoldBody(w, r, &body) {
		return
	}
	deps := s.deps.NATSEnds
	switch {
	case (body.PodUID == "") == (body.Account == "") || strings.TrimSpace(body.Reason) == "":
		writeHoldRefusal(w, http.StatusBadRequest, "bad_request", "an end names pod_uid or account, one of the two, and a reason", nil)
		return
	case body.PodUID != "" && !kubernetesUID.MatchString(body.PodUID):
		writeHoldRefusal(w, http.StatusBadRequest, "bad_request", "pod_uid is the pod's metadata.uid, a UUID in lower case, and not its name", nil)
		return
	case !deps.On:
		writeHoldRefusal(w, http.StatusConflict, "cut_off", "this broker cuts no connection and reads no end at a sign-in: set BROKER_NATS_SERVER_NAMES with a connection-cut entry in BROKER_NATS_SERVICES first", nil)
		return
	}
	act, field, record, end := "pod_ended", "pod_uid", body.PodUID, deps.Store.EndPod
	if body.Account != "" {
		account, ofPods, err := deps.Account(body.Account)
		switch {
		case err != nil:
			writeHoldRefusal(w, http.StatusBadRequest, "bad_request", err.Error(), nil)
			return
		case ofPods:
			writeHoldRefusal(w, http.StatusBadRequest, "kubernetes_account", "a Kubernetes account is not ended: each of its pods would stay out until it gets a new token, most of an hour, so end the one pod by its pod_uid", nil)
			return
		}
		act, field, record, end = "account_ended", "account", account.Address, deps.Store.EndAccount
	}
	ended, err := end(r.Context(), record, body.Reason, operator)
	if err != nil {
		writeUnavailable(w, "DATABASE_UNAVAILABLE", "store the end of a pod or an account", err)
		return
	}
	at := pathTime(ended.At)
	slog.Info(operatorActMessage, "act", act, field, record, "by", operator, "at", at)
	answer := natsEnd{EndedAt: at, Cut: ended.Number}
	if body.Account == "" {
		answer.PodUID = record
	} else {
		answer.Account = record
	}
	writeJSON(w, http.StatusOK, answer)
}
