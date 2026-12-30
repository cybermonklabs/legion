package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/ends"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/store/serviceends"
)

// The times of the end call. The call judges its caller once, so an operator can end the account that it
// calls with. That caller too has to lose its authority within ten seconds, so the call and its answer are
// over endCallLimit after the start of the judgement. Each step has a limit of its own, so that a database
// that stands still takes no time from the other one's step.
const (
	// endJudgeLimit is for one read in each database, both at once.
	endJudgeLimit = time.Second
	// endBrokerLimit is the longest: that write waits for each write of a right that began before it.
	endBrokerLimit = 4 * time.Second
	// endLoginLimit is for two rows that no other work holds for long.
	endLoginLimit = 3 * time.Second
	// endAnswerLimit is for a caller that reads its answer slowly, or never.
	endAnswerLimit = time.Second
	endCallLimit   = endJudgeLimit + endBrokerLimit + endLoginLimit + endAnswerLimit
)

// NATSEnds is what the route that ends a pod or an account needs beside NATSHold, whose operator is its one
// caller, and Enroll, whose database takes the broker's half. On is whether this broker cuts connections:
// where it does not, no sign-in at the hub reads the ends in Store, so the route stores none. Account reads an
// account as a setting names it, with whether it is one that pods run as.
type NATSEnds struct {
	Store   ends.Store
	On      bool
	Account func(text string) (account identity.Account, ofPods bool, err error)
}

// natsEndBody is POST /v1/nats/ends' body, which names a pod or an account and not both.
type natsEndBody struct {
	// The uid of the pod that ends, as Kubernetes writes it: a UUID in lower case.
	PodUID string `json:"pod_uid,omitempty"`
	// The Google service account whose tokens end, google:<email>.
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
	natsEndMeets
}

// natsEndMeets is what an end that the broker's database has stored met there.
type natsEndMeets struct {
	// Each machine login that the end takes, also one that an earlier call for it took.
	LauncherLogins []natsEndLogin `json:"launcher_logins"`
	// Each live pane registration of the account, which goes on.
	PaneRegistrations []natsEndHolder `json:"pane_registrations"`
	// The live binding of the actor whose account ended, which goes on; absent without one.
	ActorBinding *natsEndHolder `json:"actor_binding,omitempty"`
	// How many enrollments of the pod all calls for it have ended; zero for an account.
	EnrollmentsEnded int64 `json:"enrollments_ended"`
}

type natsEndLogin struct {
	ID string `json:"id"`
	// How many sessions run under it now, which go on.
	RunningSessions int64 `json:"running_sessions"`
}

type natsEndHolder struct {
	Session    string `json:"session"`
	Generation int64  `json:"generation"`
}

// natsEndUnconfirmed is POST /v1/nats/ends' 503: not both databases have confirmed the end.
type natsEndUnconfirmed struct {
	// DATABASE_UNAVAILABLE.
	Code string `json:"code"`
	// Which half is stored, and which one is not confirmed.
	Error string `json:"error"`
	// Absent where the broker's half is not confirmed.
	*natsEndMeets
}

var kubernetesUID = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

// IsPodUID says whether text can be the metadata.uid of a pod.
func IsPodUID(text string) bool { return kubernetesUID.MatchString(text) }

// The log's line of an operator's act. An operator's guide searches the log for it, and after a restore broker
// end-restored-rights takes the ends since the backup from it.
const (
	OperatorActMessage = "login: an operator's act was stored"

	ActField        = "act"
	ActPodEnded     = "pod_ended"
	ActAccountEnded = "account_ended"
	ActHoldChanged  = "hold_changed"

	ActPodField     = "pod_uid"
	ActAccountField = "account"
	ActByField      = "by"
	ActAtField      = "at"
)

func (s *server) endedAtTheLogin(ctx context.Context, who identity.Caller) error {
	if !s.deps.NATSEnds.On {
		return nil
	}
	ended, err := s.deps.NATSEnds.Store.IsEnded(ctx, who.Pod, who.Account.Address, who.IssuedAt)
	switch {
	case err != nil:
		return fmt.Errorf("%w: %w", serviceends.ErrUnjudged, err)
	case ended:
		return serviceends.ErrEnded
	}
	return nil
}

func (s *server) refuseEndedCaller(w http.ResponseWriter, r *http.Request, who identity.Caller) (refused bool) {
	err := s.endedAtTheLogin(r.Context(), who)
	return refuseHoldEnded(w, err) || refuseJudged(w, err)
}

// endCaller is operatorCaller for the call that ends a pod or an account. One database that can be read is
// enough to judge the caller, so that the operator can end a pod while the other one is away. Where this
// broker cuts no connection, that has to be its own. The body is in before the judgement, so that a slow
// caller takes none of the call's time.
func (s *server) endCaller(w http.ResponseWriter, r *http.Request) (caller, bool) {
	verified, err := s.verifyHoldOperator(r)
	if err != nil {
		s.refuseHoldCaller(w, "verify the operator's platform token", err)
		return caller{}, false
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxJSONBodyBytes+1))
	if err != nil {
		writeHoldRefusal(w, http.StatusBadRequest, "bad_request", "the request's body did not arrive whole", nil)
		return caller{}, false
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	if err := http.NewResponseController(w).SetWriteDeadline(time.Now().Add(endCallLimit)); err != nil {
		slog.Warn("broker: the answer to an end has no time limit of its own", "error", err)
	}
	ctx, cancel := s.clock.WithTimeout(r.Context(), endJudgeLimit)
	defer cancel()
	var atBroker, atLogin error
	var asking sync.WaitGroup
	asking.Go(func() { atBroker = s.deps.OpenAnswers.Check(ctx, callerOrigin(verified)) })
	asking.Go(func() { atLogin = s.endedAtTheLogin(ctx, verified) })
	asking.Wait()
	unread := errors.Join(atBroker, atLogin)
	switch {
	case errors.Is(unread, serviceends.ErrEnded):
		refuseHoldEnded(w, serviceends.ErrEnded)
		return caller{}, false
	case atBroker != nil && (atLogin != nil || !s.deps.NATSEnds.On):
		refuseJudged(w, unread)
		return caller{}, false
	case unread != nil:
		logUnavailable("read in one of two databases whether the operator's own pod or account has ended", unread)
	}
	return caller{operator: verified.Account.Address}, true
}

func (s *server) endAtTheBroker(ctx context.Context, end serviceends.End) (met enroll.Inspection, err error) {
	ctx, cancel := s.clock.WithTimeout(ctx, endBrokerLimit)
	defer cancel()
	err = pgx.BeginTxFunc(ctx, s.deps.Enroll.Store.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		met, err = s.deps.Enroll.EndService(ctx, tx, end)
		return err
	})
	return met, err
}

func (s *server) endAtTheLogin(ctx context.Context, end serviceends.End) (ends.Ended, error) {
	ctx, cancel := s.clock.WithTimeout(ctx, endLoginLimit)
	defer cancel()
	store := s.deps.NATSEnds.Store
	if end.Kind == serviceends.KindPod {
		return store.EndPod(ctx, end.Record, end.Reason, end.By)
	}
	return store.EndAccount(ctx, end.Record, end.Reason, end.By)
}

func unconfirmedEnd(atBroker, atLogin error) string {
	const again = " Send the call again from a caller that this end does not name."
	switch {
	case atBroker == nil:
		return "HTTP refusal is stored. The end at the hub is not confirmed. The hub may still admit the ended pod or account." + again
	case atLogin == nil:
		return "The end at the hub is stored. HTTP refusal is not confirmed. Broker routes may still accept the ended pod's or account's token." + again
	}
	return "Neither HTTP refusal nor the end at the hub is confirmed." + again
}

func meetsOf(met enroll.Inspection) natsEndMeets {
	meets := natsEndMeets{LauncherLogins: []natsEndLogin{}, PaneRegistrations: []natsEndHolder{}, EnrollmentsEnded: met.Enrollments}
	for _, login := range met.Logins {
		meets.LauncherLogins = append(meets.LauncherLogins, natsEndLogin{ID: login.ID.String(), RunningSessions: login.Sessions})
	}
	for _, pane := range met.Panes {
		meets.PaneRegistrations = append(meets.PaneRegistrations, natsEndHolder{Session: pane.Session, Generation: pane.Generation})
	}
	if met.Binding != nil {
		meets.ActorBinding = &natsEndHolder{Session: met.Binding.Session, Generation: met.Binding.Generation}
	}
	return meets
}

func writeEndUnconfirmed(w http.ResponseWriter, status int, code string, meets *natsEndMeets, atBroker, atLogin error) {
	logUnavailable("store the end of a pod or an account", errors.Join(atBroker, atLogin), "broker_stored", atBroker == nil, "login_stored", atLogin == nil)
	writeJSON(w, status, natsEndUnconfirmed{Code: code, Error: unconfirmedEnd(atBroker, atLogin), natsEndMeets: meets})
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
	case body.PodUID != "" && !IsPodUID(body.PodUID):
		writeHoldRefusal(w, http.StatusBadRequest, "bad_request", "pod_uid is the pod's metadata.uid, a UUID in lower case, and not its name", nil)
		return
	case !deps.On:
		writeHoldRefusal(w, http.StatusConflict, "cut_off", "this broker cuts no connection and reads no end at a sign-in: set BROKER_NATS_SERVER_NAMES with a connection-cut entry in BROKER_NATS_SERVICES first", nil)
		return
	}
	act, field := ActPodEnded, ActPodField
	end := serviceends.End{Kind: serviceends.KindPod, Record: body.PodUID, Reason: body.Reason, By: operator}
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
		act, field = ActAccountEnded, ActAccountField
		end.Kind, end.Record = serviceends.KindAccount, account.Address
	}
	// A caller that goes away after the first half still gets the second one.
	ctx := context.WithoutCancel(r.Context())
	met, atBroker := s.endAtTheBroker(ctx, end)
	stored, atLogin := s.endAtTheLogin(ctx, end)
	if atBroker != nil || atLogin != nil {
		var meets *natsEndMeets
		if atBroker == nil {
			meets = new(meetsOf(met))
		}
		writeEndUnconfirmed(w, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", meets, atBroker, atLogin)
		return
	}
	answer := natsEnd{EndedAt: pathTime(stored.At), Cut: stored.Number, natsEndMeets: meetsOf(met)}
	line := []any{ActField, act, field, end.Record, ActByField, operator, ActAtField, answer.EndedAt,
		"launcher_logins", answer.LauncherLogins, "pane_registrations", answer.PaneRegistrations, "enrollments_ended", answer.EnrollmentsEnded}
	if answer.ActorBinding != nil {
		line = append(line, "actor_binding", *answer.ActorBinding)
	}
	s.deps.ActLines.write(OperatorActMessage, line...)
	if end.Kind == serviceends.KindPod {
		answer.PodUID = end.Record
	} else {
		answer.Account = end.Record
	}
	writeJSON(w, http.StatusOK, answer)
}
