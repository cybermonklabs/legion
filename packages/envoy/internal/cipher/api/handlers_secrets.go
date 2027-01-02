package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
)

// settingsResponse is GET /v1/settings's answer: the store the agent secrets live in, its prefix
// and, per store, where (Fields).
type settingsResponse struct {
	// Which secret store holds the agent secrets, by its registry name (BROKER_SECRETS_STORE):
	// aws-secrets-manager, gcp-secret-manager or memory. A broker from before this field
	// answered none, and held them in AWS Secrets Manager.
	Store string `json:"store"`
	// The name prefix every agent secret sits under: with aws-secrets-manager a Secrets Manager
	// name prefix ending in "/", with gcp-secret-manager projects/<project number>/secrets/<secret-id
	// prefix>-. The secret a session asks for as DEEL_API_KEY is <prefix>deel-api-key.
	SecretsPrefix string `json:"secrets_prefix"`
	// JudgeKeys is each key the broker serves whose judge tag gives the model judge seconds of it
	// (policy.TagJudge), by name, with those seconds and the guidance the judge decides it on — the
	// key's own guidance tag, never a value — and absent where no key carries one. It is what
	// `agent-secrets secret show` reads to say who decides a request for a key and what the judge
	// will look for, so an agent can meet the guidance on its first request. It is the live
	// policy's answer; a broker that runs no judge sends such a request to its person. An
	// administrator's key or an Anthropic federation key is named here when its judge tag gives
	// it seconds, and its person decides it all the same (policy.Secret.PersonApprovesEveryRelease);
	// `secret show` reads its tags.
	JudgeKeys map[string]judgeKey `json:"judge_keys,omitempty"`
	// Always true: this broker reads a secret's type from the type tag (policy.TagType), and the
	// old kind tag only where type is absent. A broker from before the type tag sends no such
	// field and reads no type tag, so it serves a secret that carries type alone as a stored
	// secret, and `agent-secrets` writes no typed secret through a broker that does not say this.
	SecretTypeTag bool `json:"secret_type_tag"`
	// True when the store can report the exact version returned with a fresh value read.
	// Omitted when the store cannot confirm a version.
	SecretVersionReadback bool `json:"secret_version_readback,omitempty"`
	// Always true: this broker takes approver_issuer, approver_subject and
	// approver_session_generation in a machine login's approve (decideBody), records the account on
	// the login it mints and refuses an approval they place before a replacement (403
	// APPROVER_REPLACED). It is for a Dispatch that records accounts, which would send them only
	// to a broker that says this, since a broker from before them refuses a decision body carrying
	// any of them 400 INVALID_DECISION. Dispatch in this tree sends none of them.
	ApproverFields bool `json:"approver_fields"`
	// Kinds is each kind the profiles file declares, in the file's order, with the variables it
	// declares, [] for a kind that declares none: a client reads it to find a dotted name's kind,
	// and where that name's placeholder goes, before it asks for the name. It is [] for a file that
	// declares no kind, as for a broker with no profiles file or no policy. Always written: a broker
	// from before this field writes none.
	Kinds []settingsKind `json:"kinds"`
	// PersonDomain is BROKER_PERSON_DOMAIN, the domain whose people store their own containers
	// through PUT /v1/operator/containers/{name}: what `agent-secrets container set` reads to name
	// the container a person stores in. It is absent on a broker that writes no container.
	PersonDomain string `json:"person_domain,omitempty"`
	// PersonContainers are the kinds of container BROKER_PERSON_CONTAINERS declares, each with its
	// type, tiers, scopes and github_owners: what `agent-secrets container set` reads to refuse an
	// undeclared kind or tier and to check a value's type before it sends it. It is absent on a
	// broker that writes no container.
	PersonContainers []policy.ContainerKind `json:"person_containers,omitempty"`
	// Fields are the contributors' own fields (Deps.SettingsFields), written after the ones above
	// by MarshalJSON: the store's and the identity providers', each documented in its own
	// SettingsFields struct.
	Fields map[string]string `json:"-" refgen:"store-settings"`
}

// fixedSettingsFields are the JSON names of settingsResponse's own fields, read from its tags as
// encoding/json reads them, which no store's field may take (CheckSettingsFields).
var fixedSettingsFields = func() []string {
	t := reflect.TypeFor[settingsResponse]()
	var names []string
	for i := range t.NumField() {
		if name, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ","); name != "" && name != "-" {
			names = append(names, name)
		}
	}
	return names
}()

// CheckSettingsFields refuses contributors' fields of GET /v1/settings (Deps.SettingsFields,
// StoreSettings.Fields) that take the name of one of the answer's own. Register checks a broker of
// one store; a broker that can switch stores checks each one's at its start.
func CheckSettingsFields(fields map[string]string) error {
	for key := range fields {
		if slices.Contains(fixedSettingsFields, key) {
			return fmt.Errorf("holds %s, a fixed field of GET /v1/settings", key)
		}
	}
	return nil
}

// MarshalJSON writes r's fields, and then the store's own Fields, as one object.
func (r settingsResponse) MarshalJSON() ([]byte, error) {
	type fixed settingsResponse
	body, err := json.Marshal(fixed(r))
	if err != nil || len(r.Fields) == 0 {
		return body, err
	}
	fields, err := json.Marshal(r.Fields)
	if err != nil {
		return nil, err
	}
	return append(append(body[:len(body)-1], ','), fields[1:]...), nil
}

// judgeKey is one key in settingsResponse.JudgeKeys.
type judgeKey struct {
	// Seconds is the longest grant the judge makes of the key, its default lifetime too.
	Seconds int64 `json:"seconds"`
	// Guidance is the key owner's instruction to the judge, "" for a key that carries none.
	Guidance string `json:"guidance,omitempty"`
	// Source is the stored secret a profile is made from, whose judge and guidance tags these
	// are, and absent for a name served as itself. A source that profiles of other names use is
	// served only through them, so `secret show` of it finds its judged profiles by this field.
	Source string `json:"source,omitempty"`
}

// settingsKind is one kind in settingsResponse.Kinds.
type settingsKind struct {
	// The kind's name, one lowercase word, as a secret's proxy tag names it.
	Name string `json:"name"`
	// The variables the kind declares, in the kind's order, which a client puts the placeholder of
	// a name behind the kind in; [] for a kind that declares none.
	Variables []string `json:"variables"`
}

// readSettings is GET /v1/settings: public, since it answers only the broker's own configuration —
// where the secrets live, which names the judge decides and on what guidance, and which kinds the
// profiles file declares — and no secret's value, and since two of its callers hold no credential
// of the broker's when they read it: a machine's `agent-secrets` reads google_exchange_audience (a
// field of the google identity provider's) to mint the identity token it trades for its first
// credential (machineSource), and the secret forms read the store, the prefix and the key under
// the cloud credential alone, with no identity at the broker at all.
func (s *server) readSettings(w http.ResponseWriter, r *http.Request) {
	set := s.livePolicy()
	store := s.deps.storeOf(set)
	resp := settingsResponse{Store: store.Name, SecretsPrefix: store.Prefix,
		SecretTypeTag: true, ApproverFields: true, Kinds: []settingsKind{}, Fields: store.Fields}
	_, resp.SecretVersionReadback = set.Store().(secretstore.VersionedReader)
	if store.Writer != nil && len(s.deps.PersonContainers.Kinds) != 0 {
		resp.PersonDomain, resp.PersonContainers = s.deps.PersonContainers.Domain, s.deps.PersonContainers.Kinds
	}
	if set != nil {
		for _, kind := range set.Kinds() {
			variables := kind.Variables
			if variables == nil {
				variables = []string{}
			}
			resp.Kinds = append(resp.Kinds, settingsKind{Name: kind.Name, Variables: variables})
		}
		for name, secret := range set.Secrets {
			seconds, judged := set.JudgeSeconds(name)
			if !judged {
				continue
			}
			if resp.JudgeKeys == nil {
				resp.JudgeKeys = map[string]judgeKey{}
			}
			key := judgeKey{Seconds: int64(seconds), Guidance: secret.Guidance}
			if secret.Profile != nil && secret.Profile.Source != "" && secret.Profile.Source != name {
				key.Source = secret.Profile.Source
			}
			resp.JudgeKeys[name] = key
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

// rereadResponse is POST /v1/secrets/{name}/reread's answer to a session (rereadSecret).
type rereadResponse struct {
	// The name reread, as the path gave it.
	Name string `json:"name"`
	// True when the broker now serves the secret.
	Served bool `json:"served"`
	// Why the broker does not serve it, absent when it does: "absent" (no secret under the prefix
	// carries the name, or the one that does is scheduled for deletion) or the reason the broker
	// refused the secret, the one its policy-refused log line names (such as owner-tag-missing or
	// no-current-value).
	Reason string `json:"reason,omitempty"`
	// The type the broker serves the secret as, while it serves it: github-app or google-login, or
	// absent for a stored secret, whose grants release its stored value. A person who retags a
	// secret to a type reads it here before storing the key the type mints from: a stale store read
	// can still serve the secret as stored.
	Type string `json:"type,omitempty"`
	// The full store version resource read fresh and validated by the answering broker.
	// Omitted unless the caller requests confirmation and policy permits it to use the secret.
	Version string `json:"version,omitempty"`
}

// rereadAccepted is POST /v1/secrets/{name}/reread's answer to a caller that sends no Proof
// header: one body, the same for every name, written before the reread reads the store
// (rereadSecret), so neither what it says nor how long it takes says whether the store holds the
// name.
type rereadAccepted struct {
	// Always true: the broker took the reread and runs it after this answer. It says nothing of
	// what the broker then serves; only a session's call is answered that.
	Accepted bool `json:"accepted"`
	// Always RereadAcceptedReason, the same for every name, so it tells nothing about the store.
	// It is here for an agent-secrets from before this answer, which reads the body as a refusal
	// and prints its reason: that line then says why, and what to do.
	Reason string `json:"reason"`
}

// RereadAcceptedReason is the reason every 202 of the reread route carries (rereadAccepted): the
// words an agent-secrets from before that answer prints in its `(reason=…)` slot, where it reads
// the 202 as a refusal.
const RereadAcceptedReason = "the reread was taken; this broker says what it serves only to a signed session, so upgrade agent-secrets to the broker's release (the write stands)"

// rereadSecret is POST /v1/secrets/{name}/reread: open to any caller and rate-limited per source
// address and broker-wide (refuseReread) before any work, it reads the one secret from the store
// (policy.Current.RefreshOne) and tells every other pod serving the same database to reread it
// too (notifyPeers), so one call reaches the whole fleet rather than the pod the load balancer
// happened to pick. A name no secret can carry is 400 SECRET_NAME_INVALID, a check of the name's
// shape alone, the same for every caller.
//
// Whether it says what the broker serves depends on the caller, never on the name. A caller that
// sends no Proof header is answered 202 and rereadAccepted at once, and the reread runs after that
// answer (rereadAfterAnswer): the answer is the same for a name the store holds as for one it does
// not, and so is when it comes, which a reread the caller waited on would not give, since the
// store takes one call to say it holds no such secret and more to describe one it holds. Such
// callers still need the reread itself — the secret forms of an `agent-secrets` with no broker
// identity, a person's own curl after a write — so it is run, not dropped, and costs what it
// always did: the same two buckets meter it.
//
// A caller that sends a Proof header must be a session the broker authenticates, as on every
// session route (sessionCaller: 401 PROOF_INVALID, or 503 when the proof cannot be checked), and
// one whose enrollment names a person Dispatch holds is refused as on every session route
// (refuseHeld of the operator its proof's verification read: 403 MEMBERSHIP_HELD, or 503
// HOLD_UNCHECKABLE). Any other is answered as before, once the reread is done: whether the broker
// serves the name, why not, and as which type. That is more than a request for the secret tells a
// session, which is refused UNKNOWN_SECRET alike for a name no secret carries and for a secret
// the broker refuses.
// A session's reread whose caller went away first (context.Canceled) is the caller's leaving, not
// the broker's failure, so it logs nothing, as the miss path logs nothing for one, and its 503
// REQUEST_ENDED is counted cancelled (answer.Recorder.NoteCallerEnded), not failed: anyone can
// end a request, and the "broker: reread secret failed" line must report only the broker's own
// failures to whoever reads its ERROR lines. A reread that passed the request bound
// (context.DeadlineExceeded) waited on a store too slow to answer, which is such a failure: 500
// INTERNAL and that line. A reread that cannot use the committed policy head, after the one
// catch-up load it may run (policy.ErrPolicyStale: the head moved again under that load, or this
// process's profile generation, file or configuration cannot reach it), is 503 POLICY_STALE, and
// one run after a 202 logs it at WARN as a deferred reread, never as "broker: reread secret
// failed". The peers are told on the 200, and after a reread whose request ended
// during its value read alone (policy.ErrValueUnchecked), which has already put the tags it read
// in force here, whichever way its request ended, and after a reread of a word's name whose own
// read failed once the reread of the word's App had merged (policy.ErrWordNameUnread), whose 500
// INTERNAL is that failure's.
func (s *server) rereadSecret(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	recorder := answer.FromContext(r.Context())
	recorder.NoteSecrets(name)
	if s.refuseReread(w, r) {
		return
	}
	if err := s.deps.Policy.CheckName(name); err != nil {
		writeError(w, http.StatusBadRequest, "SECRET_NAME_INVALID", err.Error())
		return
	}
	if r.Header.Get("Proof") == "" {
		writeJSON(w, http.StatusAccepted, rereadAccepted{Accepted: true, Reason: RereadAcceptedReason})
		s.rereadAfterAnswer(r.Context(), name)
		return
	}
	recorder.NoteCaller(answer.CallerUnauthenticated, "")
	who, ok := s.sessionCaller(w, r, "PROOF_INVALID", "proof invalid: not live")
	if !ok {
		return
	}
	recorder.NoteCaller(who.principal(authProof).record())
	if s.refuseHeld(w, r, who.enrollmentOperator) {
		return
	}
	lk, err := s.refreshAndTell(r.Context(), name, nil)
	switch {
	case err != nil && errors.Is(r.Context().Err(), context.Canceled):
		recorder.NoteCallerEnded()
		writeError(w, http.StatusServiceUnavailable, "REQUEST_ENDED", "the request ended before the reread finished; send it again")
		return
	case writePolicyStale(w, "reread secret", err):
		return
	case err != nil:
		writeInternal(w, "reread secret", err)
		return
	}
	resp := rereadResponse{Name: name, Served: lk.Served, Reason: lk.Reason}
	if lk.Served {
		resp.Type = lk.Secret.Type()
		if r.URL.Query().Get("confirm_version") == "true" && s.deps.Machine != nil {
			version, err := s.deps.Policy.ConfirmedVersion(r.Context(), name, lk, func(set *policy.Set, names []string) (bool, error) {
				return s.deps.Machine.MayConfirmSecretVersion(r.Context(), who.enrollment, set, names)
			})
			if err != nil && !errors.Is(r.Context().Err(), context.Canceled) {
				var membership *projectaccess.MemberKindUncheckable
				if errors.As(err, &membership) {
					err = fmt.Errorf("check membership of %s: %w", membership.Person, membership.Err)
				}
				slog.WarnContext(r.Context(), "broker: confirm secret version failed", "name", name, "error", err)
			}
			resp.Version = version
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

// refreshAndTell rereads name on ctx (policy.Current.RefreshOne) and tells the other pods to
// reread it too (notifyPeers) once this pod has merged what it read: when the reread succeeded,
// when only its value read was cut (policy.ErrValueUnchecked), since the tags it read are in
// force here then too, and when the read of a word's own name failed after the reread of the
// word's App had merged (policy.ErrWordNameUnread), since the App's new state is in force here. It
// is the one place both of the route's rereads, a session's and the one
// run after a 202, decide whether the peers are told, and it hands the fan-out's caller what the
// reread moved (policy.Lookup.Moved, Deps.NotifyReread).
func (s *server) refreshAndTell(ctx context.Context, name string, beforeNotify func()) (policy.Lookup, error) {
	lk, err := s.deps.Policy.RefreshOne(ctx, name)
	if err == nil || errors.Is(err, policy.ErrValueUnchecked) || errors.Is(err, policy.ErrWordNameUnread) {
		if beforeNotify != nil {
			beforeNotify()
		}
		s.notifyPeers(ctx, name, lk.Moved)
	}
	return lk, err
}

// rereadAfterAnswer runs the reread rereadSecret has already answered a caller with no Proof
// header for, and then tells the peers, on a goroutine of its own: the caller's answer is written
// and its handler returns without waiting on the store, so the connection the caller holds closes
// or serves its next request at the same moment whatever the store holds. It keeps every value on
// the request's context and drops its cancellation, as notifyPeers does, since the answer is
// written as soon as this starts, and it bounds the reread by rereadAfterAnswerTimeout instead.
// What it bounds is no more than the buckets admit: refuseReread spent a token before this was
// started, so the rereads in flight are at most what those buckets let through in one timeout.
//
// No caller waits on it, so a store or writer lock failure is the broker's and logs
// "broker: reread secret failed". A reread whose value read alone the bound cuts has merged its
// tags, so it tells the peers all the same (refreshAndTell); one cut before that merge tells none.
// It runs outside net/http's handler goroutine, so it recovers a panic and logs the step that
// panicked: "broker: reread panicked" or "broker: peer notice panicked". Nor does srv.Shutdown
// wait for it, so Deps.Detached counts work that starts before Wait begins. A reread answered
// after Wait begins is neither counted nor run, since the pod is stopping, and logs
// "broker: reread after its answer was not run because the pod is stopping", so no WaitGroup Add
// races its Wait.
func (s *server) rereadAfterAnswer(ctx context.Context, name string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), rereadAfterAnswerTimeout)
	if !s.deps.Detached.start() {
		cancel()
		slog.Warn("broker: reread after its answer was not run because the pod is stopping", "name", name)
		return
	}
	go func() {
		defer s.deps.Detached.done()
		defer cancel()
		notifying := false
		defer func() {
			p := recover()
			if p == nil {
				return
			}
			err, stack := fmt.Errorf("panic: %v", p), string(debug.Stack())
			if notifying {
				slog.Error("broker: peer notice panicked", "name", name, "error", err, "stack", stack)
				return
			}
			slog.Error("broker: reread panicked", "name", name, "error", err, "stack", stack)
		}()
		if _, err := s.refreshAndTell(ctx, name, func() { notifying = true }); err != nil {
			if errors.Is(err, policy.ErrPolicyStale) {
				slog.Warn("broker: reread secret deferred until the policy catches up", "name", name, "error", err)
			} else {
				slog.Error("broker: reread secret failed", "name", name, "error", err)
			}
		}
	}()
}

// rereadAfterAnswerTimeout bounds the reread no caller waits on (rereadAfterAnswer): the 45 seconds
// cmd/cipherd gives every request (its requestDeadline). The reread route's shorter bound
// (wire.ReleaseDeadline) is for a session that waits on its reread and gives up after 30 seconds;
// nobody waits on this one. A peer notice has notifyRereadTimeout of its own after the metadata
// merge; a timeout before that merge sends no notice.
const rereadAfterAnswerTimeout = 45 * time.Second

// notifyPeers tells the other pods to reread name (Deps.NotifyReread) once this pod's own reread
// of it has merged what it read into the live policy: on a session's 200, and on the answer of a
// reread whose request ended during its value read alone (policy.ErrValueUnchecked), the 503
// REQUEST_ENDED of a caller that went away or the 500 of a reread that passed the request bound,
// which serves the tags it read here as a 200 would, and of a reread of a word's name whose own
// read failed after its App's reread had merged (policy.ErrWordNameUnread), which serves the
// App's new state here; and once a reread run after its answer
// (rereadAfterAnswer) has done the same. A reread that merged nothing
// - a name no secret can carry, a request that ended before or during the metadata read, a store
// that failed, or the 429 refuseReread wrote before any work - is nothing for a peer to copy, and
// neither calls it for any of them. ctx is the context the reread ran on, whose values it keeps,
// and moved the names whose value that reread may have moved (policy.Lookup.Moved).
//
// It notifies on every reread that merged, whether or not the broker now serves the name.
// Notifying only when the live answer changed would need RefreshOne to report a change it does
// not report, and would still leave a hole: a pod whose own five-minute reload had already caught
// the retag would answer "unchanged" and tell nobody, leaving its peers stale for up to a reload.
// Notifying always is also the arithmetic RereadOverallFor divides a store's fleet budget by, and
// a reread a notification drives takes no token from any of this package's buckets - the pod that
// served the original call already paid for it - so one accepted reread costs the fleet one store
// read per pod, and the fleet's whole store traffic is one pod's derived rate times the replica
// count squared, which is that budget again.
//
// The fan-out deliberately drops ctx's cancellation, which for a session's call fires as soon as
// the answer is written and which a caller that hangs up mid-reread fires earlier still: the local
// reread has already merged what it read, and this pod serves it, so that caller must not be able
// to stop the other pods from learning of it. It keeps every value on the context, as this
// repository's other detached work does (context.WithoutCancel): only the cancellation is in the
// way. The handler answers as it would whatever the fan-out does, since nothing about it changes
// what this pod now serves.
//
// Only this public route notifies; the call is deliberately not inside policy.Current.RefreshOne.
// RefreshOne's other caller is the miss path in requests/machine_state.go, which is bounded per
// enrollment and per process and already heals a new secret on first use; fanning that out would
// spend every peer a store read for a name that peer may never be asked for.
func (s *server) notifyPeers(ctx context.Context, name string, moved []string) {
	if s.deps.NotifyReread == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), notifyRereadTimeout)
	defer cancel()
	s.deps.NotifyReread(ctx, name, moved)
}

// notifyRereadTimeout bounds the fan-out one reread sends: a single Postgres NOTIFY on the shared
// pool, which either goes out at once or is waiting for a connection the requests behind it need
// back. It is short because the pod's own reread has already succeeded by the time it runs, and
// every peer's five-minute reload is the backstop for a notification that never goes out.
const notifyRereadTimeout = 5 * time.Second
