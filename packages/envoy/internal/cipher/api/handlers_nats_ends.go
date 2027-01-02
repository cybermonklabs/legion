package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/ends"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/store/serviceends"
)

// Each half of an end has a limit of its own, so that a database that stands still takes no time from the other
// half. The broker's half stores the end at once and then waits for what was let in before it, so its limit is the
// longer one.
const (
	endBrokerLimit = 4 * time.Second
	endLoginLimit  = 3 * time.Second
)

// NATSEnds is what the route that ends a pod or an account needs beside NATSHold, whose operator is its one
// caller, and Enroll, whose database takes the half of the end that the broker's own routes go by. Store takes
// the other half, for the sign-ins at the hub. On is whether this broker cuts connections: where it does not, no
// sign-in reads the ends in Store, so the route stores the first half alone. Account reads an account as a
// setting names it, with whether it is one that pods run as.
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
	// How many live machine logins this call ended.
	MachineLoginsEnded int `json:"machine_logins_ended"`
	// How many enrollments this call ended: those that run in the pod, or the sessions that the account's machine
	// logins enrolled.
	EnrollmentsEnded int `json:"enrollments_ended"`
	// The session of each pane that the ended account registered and whose registration goes on, for up to 24
	// hours, and an empty list where there is none; absent for a pod.
	PanesThatGoOn []string `json:"panes_that_go_on,omitzero"`
}

const natsEndsRoute = "/v1/nats/ends"

var kubernetesUID = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

// operatorActMessage and the fields beside it are what an operator's guide searches the log for.
const operatorActMessage = "login: an operator's act was stored"

// hubEnds is NATSEnds.Store with pool in place of the broker's own, where the login's tables stand in the broker's
// database.
func (s *server) hubEnds(pool *pgxpool.Pool) ends.Store {
	hub := s.deps.NATSEnds.Store
	if hub.Pool == s.deps.Enroll.Store.Pool {
		hub.Pool = pool
	}
	return hub
}

func (s *server) hasEnded(ctx context.Context, pool *pgxpool.Pool, who identity.Caller) (bool, error) {
	ended, err := serviceends.Store{Pool: pool}.Ended(ctx, callerOrigin(who))
	if err != nil || ended[0] || !s.deps.NATSEnds.On {
		return err == nil && ended[0], err
	}
	return s.hubEnds(pool).IsEnded(ctx, who.Pod, who.Account.Address, who.IssuedAt)
}

func (s *server) admitOperator(w http.ResponseWriter, r *http.Request, pool *pgxpool.Pool, who identity.Caller) (caller, bool) {
	ended, err := s.hasEnded(r.Context(), pool, who)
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

func (s *server) endAtTheBroker(ctx context.Context, end serviceends.End) (enroll.Ended, error) {
	ctx, cancel := s.clock.WithTimeout(ctx, endBrokerLimit)
	defer cancel()
	return s.deps.Enroll.EndService(ctx, end)
}

var errCutOff = errors.New("this broker cuts no connection, so it stores no end for the hub")

func (s *server) endAtTheLogin(ctx context.Context, end serviceends.End) (ends.Ended, error) {
	if !s.deps.NATSEnds.On {
		return ends.Ended{}, errCutOff
	}
	aside, err := s.deps.Enroll.Store.Aside()
	if err != nil {
		return ends.Ended{}, err
	}
	hub := s.hubEnds(aside)
	ctx, cancel := s.clock.WithTimeout(ctx, endLoginLimit)
	defer cancel()
	if end.Kind == serviceends.KindPod {
		return hub.EndPod(ctx, end.Record, end.Reason, end.By)
	}
	return hub.EndAccount(ctx, end.Record, end.Reason, end.By)
}

func writeEndUnconfirmed(w http.ResponseWriter, end serviceends.End, atBroker, atLogin error) {
	line := []any{"kind", end.Kind, "record", end.Record, "by", end.By}
	recorder := answer.FromWriter(w)
	const unavailable = "DATABASE_UNAVAILABLE"
	told := "Neither is confirmed. Send the call again."
	switch {
	case atBroker == nil:
		told = "The routes refuse it already. The hub is not confirmed. Send the call again."
		reason := unavailable
		if errors.Is(atLogin, errCutOff) {
			reason = "cut_off"
		}
		slog.Warn("broker: an end is confirmed for the routes and not for the hub",
			append(recorder.RefusalFields(reason), append(line, "error", atLogin)...)...)
		if reason == "cut_off" {
			writeHoldRefusal(w, http.StatusConflict, "cut_off", "The routes refuse it already. The hub does not, since this broker cuts no connection: set BROKER_NATS_SERVER_NAMES with a connection-cut entry in BROKER_NATS_SERVICES, then send the call again, for an account only within two hours.", nil)
			return
		}
	case atLogin == nil:
		told = "The hub refuses it already. The routes are not confirmed. Send the call again."
		slog.Warn("broker: an end is confirmed for the hub and not for the routes",
			append(recorder.RefusalFields(unavailable), append(line, "error", atBroker)...)...)
	default:
		logUnavailable("store the end of a pod or an account", errors.Join(atBroker, atLogin),
			append(recorder.RefusalFields(unavailable), line...)...)
	}
	writeError(w, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", told)
}

func (s *server) endNATSService(w http.ResponseWriter, r *http.Request, operator string) {
	var body natsEndBody
	if !readHoldBody(w, r, &body) {
		return
	}
	switch {
	case (body.PodUID == "") == (body.Account == "") || strings.TrimSpace(body.Reason) == "":
		writeHoldRefusal(w, http.StatusBadRequest, "bad_request", "an end names pod_uid or account, one of the two, and a reason", nil)
		return
	case body.PodUID != "" && !kubernetesUID.MatchString(body.PodUID):
		writeHoldRefusal(w, http.StatusBadRequest, "bad_request", "pod_uid is the pod's metadata.uid, a UUID in lower case, and not its name", nil)
		return
	}
	act, field := "pod_ended", "pod_uid"
	end := serviceends.End{Kind: serviceends.KindPod, Record: body.PodUID, Reason: body.Reason, By: operator}
	if body.Account != "" {
		account, ofPods, err := s.deps.NATSEnds.Account(body.Account)
		switch {
		case err != nil:
			writeHoldRefusal(w, http.StatusBadRequest, "bad_request", err.Error(), nil)
			return
		case ofPods:
			writeHoldRefusal(w, http.StatusBadRequest, "kubernetes_account", "a Kubernetes account is not ended: each of its pods would stay out until it gets a new token, most of an hour, so end the one pod by its pod_uid", nil)
			return
		}
		act, field = "account_ended", "account"
		end.Kind, end.Record = serviceends.KindAccount, account.Address
	}
	ctx := context.WithoutCancel(r.Context())
	done, atBroker := s.endAtTheBroker(ctx, end)
	stored, atLogin := s.endAtTheLogin(ctx, end)
	if atBroker != nil || atLogin != nil {
		writeEndUnconfirmed(w, end, atBroker, atLogin)
		return
	}
	at := pathTime(stored.At)
	slog.Info(operatorActMessage, "act", act, field, end.Record, "by", operator, "at", at)
	answer := natsEnd{EndedAt: at, Cut: stored.Number, MachineLoginsEnded: done.Logins, EnrollmentsEnded: done.Enrollments, PanesThatGoOn: done.PanesThatGoOn}
	if body.Account == "" {
		answer.PodUID = end.Record
	} else {
		answer.Account = end.Record
	}
	writeJSON(w, http.StatusOK, answer)
}
