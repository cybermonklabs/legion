package requests

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
)

// dryRunReserve is how long before the request's deadline RequesterOf's reads end, those of the
// database and those of Dispatch (projectaccess.ReadContext). A session it has not read by then is
// answered as unread, and the rest of the dry run and the proposal's own write still have this long.
const dryRunReserve = 15 * time.Second

// dryRunBatch is how many enrollments RequesterOf reads in one statement.
const dryRunBatch = 500

var errDryRunTime = errors.New("the dry run had no time left to read whom this session asks as")

// RequesterOf is the requester each of sessions is decided as, by enrollment id, built by the one
// function every release of a credential builds it with (requester): the person a person's own
// session is decided on, the workload spelling of every other holder, and with it the service, the
// names withheld from the session and whether its person is a restricted member.
//
// The dry run of a policy change reads it so that a recorded case is replayed as the principal
// its permits name rather than as its enrollment's stored owner, which is another string for a
// pod and carries none of those facts. It reads an enrollment that has ended as well, since a
// record outlives its session and the next session of the same principal asks the same.
//
// A session's project facts cover the project and the channel limit of each credential it is given
// with, which are not read from the policy this process serves: a change asks about the project a
// credential would move to, which no served policy holds yet. unread holds why a session has no
// requester, or why the one it has lacks its project facts: a failure to ask Dispatch is answered,
// never read as no project.
//
// Every session is read under one policy, the committed head's where this process can reach it
// (shownSet).
func (m *Machine) RequesterOf(ctx context.Context, sessions map[string][]policyrev.CredentialAttributes) (requesters map[string]policy.Requester, unread map[string]error) {
	requesters, unread = make(map[string]policy.Requester, len(sessions)), map[string]error{}
	read, cancel := projectaccess.ReadContext(ctx, 0, dryRunReserve)
	defer cancel()
	set := m.shownSet(read)
	for ids := range slices.Chunk(slices.Sorted(maps.Keys(sessions)), dryRunBatch) {
		enrollments, err := m.enrollmentsOfAnyState(read, ids)
		for _, id := range ids {
			e, held := enrollments[id]
			switch {
			case read.Err() != nil:
				unread[id] = errDryRunTime
			case err != nil:
				unread[id] = err
			case !held:
				unread[id] = pgx.ErrNoRows
			default:
				requester, missing, err := m.dryRunRequester(read, set, e, sessions[id])
				if err == nil {
					requesters[id] = requester
				}
				if missing == nil {
					missing = err
				}
				if missing != nil {
					unread[id] = missing
				}
			}
		}
	}
	return requesters, unread
}

func (m *Machine) enrollmentsOfAnyState(ctx context.Context, ids []string) (map[string]enrollmentRow, error) {
	rows, err := m.Store.Pool.Query(ctx, `select e.id::text, `+credentialColumnsOf("e")+` from enrollments e where e.id = any($1::uuid[])`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	enrollments := make(map[string]enrollmentRow, len(ids))
	for rows.Next() {
		var e enrollmentRow
		if err := rows.Scan(append([]any{&e.ID}, e.credentialDest()...)...); err != nil {
			return nil, err
		}
		enrollments[e.ID] = e
	}
	return enrollments, rows.Err()
}

// dryRunRequester is the requester of one enrollment under set. missing is why it lacks the project
// facts of credentials.
func (m *Machine) dryRunRequester(ctx context.Context, set *policy.Set, e enrollmentRow, credentials []policyrev.CredentialAttributes) (requester policy.Requester, missing, err error) {
	e.roster = m.rosterRead(set, e)
	if e.Restricted, err = m.restrictedOperator(ctx, set, e); err != nil {
		return policy.Requester{}, nil, err
	}
	names := make([]string, len(credentials))
	limits := make(map[string]policy.Secret, len(credentials))
	for i, credential := range credentials {
		names[i] = strconv.Itoa(i)
		limits[names[i]] = policy.Secret{Name: names[i], Project: credential.Project, ProjectChannels: credential.ProjectChannels}
	}
	// The credentials are the change's, and set's configuration still says whom the session acts for
	// and whether Dispatch is asked, so the facts are read under set with its secrets replaced. A
	// Machine with no policy has no set.
	var proposed policy.Set
	if set != nil {
		proposed = *set
	}
	proposed.Secrets = limits
	facts, missing := m.projectFacts(ctx, e, names, &proposed)
	if missing != nil {
		facts = projectFacts{}
	}
	requester, err = m.requester(ctx, m.Store.Pool, set, e, facts)
	return requester, missing, err
}
