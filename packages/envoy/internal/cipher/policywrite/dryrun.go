package policywrite

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/cedarpolicy"
	"github.com/sjawhar/envoy/internal/cipher/ghrequest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/store"
)

// The replay states a report's request-decision counts carry. A window that dropped a record
// cannot show every case a change alters, so it is never read as clean.
const (
	ReplayComplete = "complete"
	ReplayUnknown  = "UNKNOWN"
)

// report is the dry run, and the thing the author confirms: the items, the revision it was made
// on, the cases whose answer the change alters, what each written profile reaches before and
// after, and the counts of what it read. Its hash is the canonical digest of exactly these five
// members, so a change that moves nothing but a profile's scope moves the hash.
type report struct {
	Items         []policyrev.RowKey `json:"items"`
	BaseRevision  string             `json:"base_revision"`
	Entries       []reportEntry      `json:"entries"`
	ProfileScopes []profileScope     `json:"profile_scopes"`
	// UnproxiedProfiles is every affected profile whose token Cipher hands to the session, with
	// the policies that read a request and so hold nothing there (unproxied.go). It is in the
	// hash with the rest: a change that alters nothing but which profiles are in it is a change
	// the person confirming must be shown again.
	UnproxiedProfiles []unproxiedProfile `json:"unproxied_profiles"`
	Counts            reportCounts       `json:"counts"`
}

// reportEntry is one case whose answer the change alters.
type reportEntry struct {
	Case      string `json:"case"`
	Principal string `json:"principal"`
	Name      string `json:"name"`
	Detail    string `json:"detail,omitempty"`
	Before    string `json:"before"`
	After     string `json:"after"`
}

type reportCounts struct {
	Grants           int         `json:"grants"`
	RequestDecisions int         `json:"request_decisions"`
	InvalidRequests  int         `json:"invalid_requests"`
	Changed          int         `json:"changed"`
	NotCompared      notCompared `json:"not_compared"`
	Replay           replay      `json:"request_decision_replay"`
}

// notCompared is every case the dry run read and could not decide, with why. A case whose
// requester cannot be read is named here and never left out in silence: a report that dropped it
// would read as clean about a principal it never asked about.
//
// Count is of the cases: one case is one name that one session asked for, or one recorded
// request. Names is of the distinct names behind them, counted on the name alone, so a name two
// unreadable sessions both asked for is one name lost and never two. Cases has one line for all the
// cases of a name that share a reason. Both numbers are documented with their unit on purpose: a
// count of cases read as a count of names, or the other way about, understates or overstates the loss
// on the one line that exists to stop somebody confirming blind.
type notCompared struct {
	Count int      `json:"count"`
	Names int      `json:"names"`
	Cases []string `json:"cases"`
}

// replay says whether the window the report read holds every decision Cipher made in it.
type replay struct {
	State   string `json:"state"`
	Dropped int64  `json:"dropped"`
	Since   string `json:"since"`
}

// dryRun decides every case it can read at the base revision and at the proposed one, and reports
// each whose answer changes. It writes nothing.
func (s *Service) dryRun(ctx context.Context, head policyrev.Head, p *proposal) (json.RawMessage, string, error) {
	since := s.now().Add(-s.window())
	groups, err := s.groups(ctx)
	if err != nil {
		return nil, "", err
	}
	r := report{Items: p.items, BaseRevision: head.RevisionString(), Entries: []reportEntry{}}
	if r.Items == nil {
		r.Items = []policyrev.RowKey{}
	}
	scopes, err := s.profileScopes(p)
	if err != nil {
		return nil, "", err
	}
	r.ProfileScopes = scopes
	if r.UnproxiedProfiles, err = s.unproxiedProfiles(p); err != nil {
		return nil, "", err
	}
	affected := p.affected()
	grants, missing, err := s.grantCases(ctx, since, p, affected)
	if err != nil {
		return nil, "", err
	}
	r.Counts.Grants = len(grants)
	for _, c := range grants {
		before, beforeAt := byNameAnswer(p.current, c, groups)
		after, afterAt := byNameAnswer(p.snapshot, c, groups)
		// A grant refused before the change and after it for one reason is not altered, though the change
		// can move which of its repositories is the first that is refused.
		if before != after {
			r.Entries = append(r.Entries, reportEntry{Case: "grant", Principal: c.Principal, Name: c.Name, Before: before + beforeAt, After: after + afterAt})
		} else if why, failed := strings.CutPrefix(before, undecided); failed {
			missing[uncomparedCase{c.Name, "grant", why}]++
		}
	}
	if !s.hooks.OmitRequestDecisions {
		cases, err := s.Store.RequestDecisionCases(ctx, since)
		if err != nil {
			return nil, "", err
		}
		r.Counts.RequestDecisions = len(cases)
		live, next := rowIndex(p.base), rowIndex(p.next)
		sessions := sessionPolicies{live: live, next: next, read: map[sessionRecord]*sessionUse{}}
		for _, c := range cases {
			if c.InvalidRequest {
				// Its answer does not depend on policy, so it is counted and never replayed.
				r.Counts.InvalidRequests++
				continue
			}
			if !affected[c.Profile] {
				continue
			}
			if why := unreplayable(c, live, next); why != "" {
				missing[uncomparedCase{c.Profile, "recorded request", why}]++
				continue
			}
			before, after, detail, unread, err := s.replayCase(c, p, sessions, groups)
			if err != nil {
				return nil, "", err
			}
			if unread != "" {
				missing[uncomparedCase{c.Profile, "recorded request", unread}]++
				continue
			}
			if before != after || s.hooks.ListEveryRequestDecision {
				r.Entries = append(r.Entries, reportEntry{Case: c.Route, Principal: c.Principal, Name: c.Profile, Detail: detail, Before: before, After: after})
			}
		}
	}
	r.Counts.NotCompared = missing.report()
	dropped := int64(0)
	if !s.hooks.IgnoreDropCounts {
		if dropped, err = s.Store.RequestDecisionDrops(ctx, since); err != nil {
			return nil, "", err
		}
	}
	r.Counts.Replay = replay{State: ReplayComplete, Dropped: dropped, Since: since.UTC().Format(time.RFC3339)}
	if dropped > 0 {
		r.Counts.Replay.State = ReplayUnknown
	}
	slices.SortFunc(r.Entries, func(a, b reportEntry) int { return strings.Compare(entryKey(a), entryKey(b)) })
	r.Counts.Changed = len(r.Entries)
	return reportOf(r)
}

func entryKey(e reportEntry) string {
	return strings.Join([]string{e.Case, e.Principal, e.Name, e.Detail, e.Before, e.After}, "\x00")
}

// undecided begins the answer of a name that could not be decided.
const undecided = "error: "

// byNameAnswer is the decision on one case's name for its principal, as a grant's own decision reads it:
// the kind that allows it, or the reason it is refused, with at naming the repository its token was
// refused at where a policy decided by one. The two revisions are read with the same principal, so an
// answer that differs is the change's doing.
func byNameAnswer(snapshot *cedarpolicy.Snapshot, c grantCase, groups record.Groups) (answer, at string) {
	judge, _ := snapshot.JudgeSeconds(c.Name)
	decision, err := snapshot.Decide(policy.ActionUse, c.Name, c.Requester, c.Lifetime, policy.Target{Token: c.Token}, judge != 0, groups)
	switch {
	case err != nil:
		return undecided + err.Error(), ""
	case decision.Kind != "":
		return decision.Kind + ": " + strings.Join(decision.Policies, " "), ""
	case decision.Repository != "":
		return "deny: " + decision.Reason, " at " + decision.Repository
	default:
		return "deny: " + decision.Reason, ""
	}
}

// replayCase decides one recorded case at both revisions, with the case's own kind and lifetime.
// unread is why the two answers do not say what the change does: neither side could be decided, and
// both for the same reason, or the record lacks something the decision it holds was made on.
func (s *Service) replayCase(c store.RequestDecision, p *proposal, sessions sessionPolicies, groups record.Groups) (before, after, detail, unread string, err error) {
	principal := policy.Requester{Holder: c.Principal}
	if !strings.Contains(c.Principal, ":") {
		// A record holds the person's login where the requester was a person (ghrequest.Record), and a
		// prefixed spelling for every holder.
		principal = policy.Requester{Person: true, Operator: record.CanonicalLogin(c.Principal)}
	}
	var grant ghrequest.Grant
	var request ghrequest.Request
	var decide func(at *cedarpolicy.Snapshot, principal policy.Requester) ghrequest.Outcome
	if c.Route == "app-operation" {
		operation := strings.TrimPrefix(c.Method, "app-operation:")
		repository := ""
		if len(c.Repositories) > 0 {
			repository = c.Repositories[0]
		}
		detail = "app-operation " + operation
		if repository != "" {
			detail += " on " + repository
		}
		decide = func(at *cedarpolicy.Snapshot, principal policy.Requester) ghrequest.Outcome {
			return ghrequest.DecideAppOperation(at, principal, groups, c.Profile, operation, repository)
		}
	} else {
		grant = ghrequest.Grant{Name: c.Profile, Kind: c.Kind,
			Lifetime: policy.Lifetime{Seconds: int(c.LifetimeSeconds), Session: c.Session}, Project: c.Project, Issue: c.Issue}
		request = ghrequest.Request{Repositories: c.Repositories, APIHost: c.APIHost, Host: c.Host, Method: c.Method, Path: c.Path}
		if len(c.GraphQL) != 0 && !isJSONNull(c.GraphQL) {
			var operation ghrequest.GraphQLOperation
			if err := json.Unmarshal(c.GraphQL, &operation); err != nil {
				return "", "", "", "", fmt.Errorf("read the recorded GraphQL operation of %s: %w", c.ID, err)
			}
			request.GraphQL = &operation
		}
		detail = c.Method + " " + c.Path
		if len(c.Repositories) > 0 {
			detail += " on " + strings.Join(c.Repositories, " ")
		}
		decide = func(at *cedarpolicy.Snapshot, principal policy.Requester) ghrequest.Outcome {
			return ghrequest.Decide(at, principal, groups, grant, request)
		}
	}
	was, would := decide(p.current, principal), decide(p.snapshot, principal)
	before, after = outcomeAnswer(was), outcomeAnswer(would)
	if before == after {
		if unread = outcomeFailure(was); unread != "" {
			return before, after, detail, unread, nil
		}
	}
	if recorded := recordedAnswer(c); c.Revision == p.current.Revision() && recorded != before {
		// The policy is the one that decided the request, so the replay lacks something the decision
		// read, whatever that is, and neither of its answers says what the change does.
		return before, after, detail, "the record says " + recorded + ", and decided again at the same revision it is " + before, nil
	}
	if c.Route != "app-operation" {
		unsure, err := sessions.unsure(sessionRecord{c.Profile, principal.Person}, c.Repositories, was, would, c.Revision == p.current.Revision(),
			func(at *cedarpolicy.Snapshot, repositories []string) ghrequest.Outcome {
				one := request
				one.Repositories = repositories
				return ghrequest.Decide(at, principal, groups, grant, one)
			})
		if err != nil {
			return "", "", "", "", err
		}
		if unsure {
			return before, after, detail, sessionUnknown, nil
		}
	}
	if c.Route != "app-operation" && c.Kind != policy.Automatic {
		// A name withheld from its session takes a judge or a person, so only such a request can be
		// of one.
		withheld := principal
		withheld.Withheld = []string{c.Profile}
		was, would := outcomeAnswer(decide(p.current, withheld)), outcomeAnswer(decide(p.snapshot, withheld))
		if (was != before || would != after) && (was != would || before != after) {
			unread = withheldUnknown
		}
	}
	return before, after, detail, unread, nil
}

// withheldUnknown is why a recorded request is not compared where the change alters it for a session
// the name was withheld from and not for another, or the other way about.
const withheldUnknown = "what the change does to it turns on whether the name was withheld from the session, which the record does not say"

// recordedAnswer is the answer the record holds, as outcomeAnswer words one.
func recordedAnswer(c store.RequestDecision) string {
	outcome := ghrequest.Outcome{Allowed: c.Allowed, Policies: c.Policies}
	if !c.Allowed {
		outcome.Refusal = &ghrequest.Refusal{Reason: c.Reason, Policies: c.Policies}
	}
	return outcomeAnswer(outcome)
}

func isJSONNull(raw json.RawMessage) bool { return string(raw) == "null" }

// outcomeAnswer is one per-request decision as the report compares it: allowed with its deciding
// permits, or refused with its reason.
func outcomeAnswer(outcome ghrequest.Outcome) string {
	if outcome.Allowed {
		return "allowed: " + strings.Join(outcome.Policies, " ")
	}
	if outcome.Refusal == nil {
		return "refused"
	}
	return "refused: " + outcome.Refusal.Reason + " " + strings.Join(outcome.Refusal.Policies, " ")
}

// outcomeFailure is why Cedar decided nothing about a request, and "" for a decision it made.
func outcomeFailure(outcome ghrequest.Outcome) string {
	switch {
	case outcome.Refusal == nil || outcome.Refusal.Reason != "error":
		return ""
	case outcome.Err != nil:
		return outcome.Err.Error()
	default:
		return "these policies fail to evaluate: " + strings.Join(outcome.Refusal.Policies, " ")
	}
}
