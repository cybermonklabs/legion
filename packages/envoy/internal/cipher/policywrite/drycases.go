package policywrite

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/cedarpolicy"
	"github.com/sjawhar/envoy/internal/cipher/ghrequest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/store"
)

// grantCase is one case the dry run decides: the principal of one enrollment asking for one name, with
// its token as the request narrowed it, over the lifetime it asked for. A session-long request holds no
// lifetime_seconds, which is a session and no lifetime, never a lifetime of zero seconds: a permit that
// refuses a session-long grant answers such a case differently.
type grantCase struct {
	Requester policy.Requester
	Principal string
	Name      string
	Lifetime  policy.Lifetime
	// Token is how a release of the grant hands its token over, since the grant is decided at the
	// repositories that token reaches.
	Token policy.Token
}

// enrollmentCase is one row of the query, before the enrollment's requester is known.
type enrollmentCase struct {
	Enrollment string
	Name       string
	Token      policy.Token
	Lifetime   int32
	Session    bool
}

// caseKey is what makes two rows one case: who asks, for what, where its token reaches and for how long,
// and each fact of the session that an answer for this name can turn on. Two sessions of one person can
// differ in those facts, and a change can alter the answer of one and not of the other.
type caseKey struct {
	principal, service, name string
	target                   string
	handed                   bool
	lifetime                 policy.Lifetime
	restricted, listsPrivate bool
	// withheld and inProject are read before the change and after it.
	withheld, inProject [2]bool
}

// credentialOf is the credential a use of name is decided on: the one its profile belongs to, or the
// credential of that name.
func (i index) credentialOf(name string) (policyrev.CredentialAttributes, bool) {
	if profile, held := i.profiles[name]; held {
		name = profile.Credential
	}
	row, held := i.credentials[name]
	return row.Attributes, held
}

// projectLimited is whether a decision on the credential reads a project fact of the requester.
func projectLimited(credential policyrev.CredentialAttributes) bool {
	return credential.Project != "" || credential.ProjectChannels != ""
}

// affected is every name of a credential the change touches, on either side of it: the credential's
// own and each of its profiles'. The dry run reads the cases of these names alone. No other answer
// can change, and a report that said of an unrelated change what it could not compare would teach
// its reader to pass over the line.
func (p *proposal) affected() map[string]bool {
	touched, affected := p.touched(), map[string]bool{}
	for _, side := range []index{rowIndex(p.base), rowIndex(p.next)} {
		for name := range side.credentials {
			if touched[name] {
				affected[name] = true
			}
		}
		for name, row := range side.profiles {
			if touched[row.Credential] {
				affected[name] = true
			}
		}
	}
	return affected
}

// noProjectFacts is why a recorded request on a credential of a project is not compared.
const noProjectFacts = "the credential is limited by project, and the record of a request holds no project facts of its session"

// unreplayable is why a recorded request cannot be decided again, and "" where it can. An App
// operation is decided on no project fact, whatever its credential.
func unreplayable(c store.RequestDecision, before, after index) string {
	now, _ := before.credentialOf(c.Profile)
	then, _ := after.credentialOf(c.Profile)
	if c.Route != "app-operation" && (projectLimited(now) || projectLimited(then)) {
		return noProjectFacts
	}
	return ""
}

// sessionUnknown is why a recorded request is not compared where what the change does to it can turn on
// a fact of its session that the record lacks (cedarpolicy.Policy.TurnsOnSession).
const sessionUnknown = "what the change does to it can turn on the person, the service or the projects of its session, which the record does not say"

// sessionPolicies is what the policies on the use of each profile decide with such a fact and without
// one. It reads them once for all the records of a profile, which can be thousands.
type sessionPolicies struct {
	live, next index
	read       map[sessionRecord]*sessionUse
}

// sessionRecord is what the policies are read for: a profile, and whether the session was a person's own.
type sessionRecord struct {
	profile string
	person  bool
}

// sessionUse is the policies on the use of one profile, before the change and after it. steady is each
// side without the policies whose answer can turn on such a fact, so it decides a request the same
// whatever its session is. The others are told apart by what the change does to them, each with its
// effect by id. An edited one is removed and added.
type sessionUse struct {
	steady               [2]*cedarpolicy.Snapshot
	removed, added, kept map[string]string
}

// split is one side of the change over the use of a profile: the rows that decide a request the same
// whatever its session is, and by id the policies that can turn on one. A text nobody can parse can turn
// on anything.
func (i index) split(of sessionRecord) (steady policyrev.Rows, turning map[string]policyrev.PolicyRow) {
	turning = map[string]policyrev.PolicyRow{}
	profile, held := i.profiles[of.profile]
	if !held {
		return steady, turning
	}
	steady.Profiles = []policyrev.ProfileRow{profile}
	steady.Credentials = []policyrev.CredentialRow{i.credentials[profile.Credential]}
	for id, written := range i.policies {
		parsed, err := cedarpolicy.ParsePolicyUnchecked(id, written.Text)
		if err != nil {
			turning[id] = written
			continue
		}
		action := parsed.ActionScope()
		if !parsed.ConfersAccess() || action != "" && action != string(policy.ActionUse) || !policyCoversProfile(parsed, profile, of.profile) {
			continue
		}
		if parsed.TurnsOnSession(of.person) {
			turning[id] = written
		} else {
			steady.Policies = append(steady.Policies, written)
		}
	}
	return steady, turning
}

// over is the sessionUse of a profile and a kind of principal, and nil where no policy on either side can
// turn on such a fact.
func (s sessionPolicies) over(of sessionRecord) (*sessionUse, error) {
	if use, read := s.read[of]; read {
		return use, nil
	}
	before, live := s.live.split(of)
	after, next := s.next.split(of)
	if len(live) == 0 && len(next) == 0 {
		s.read[of] = nil
		return nil, nil
	}
	use := &sessionUse{removed: map[string]string{}, added: map[string]string{}, kept: map[string]string{}}
	for i, rows := range []policyrev.Rows{before, after} {
		snapshot, err := cedarpolicy.NewSnapshot(0, rows)
		if err != nil {
			return nil, fmt.Errorf("compile the policies on %s that turn on nothing of a session: %w", of.profile, err)
		}
		use.steady[i] = snapshot
	}
	for id, row := range live {
		// A policy of the same text can still answer otherwise after the change, so it is then one policy
		// before it and another after it.
		if other, held := next[id]; held && other.Text == row.Text && answersAlike(row, before, after) {
			use.kept[id] = row.Effect
		} else {
			use.removed[id] = row.Effect
		}
	}
	for id, row := range next {
		if _, kept := use.kept[id]; !kept {
			use.added[id] = row.Effect
		}
	}
	s.read[of] = use
	return use, nil
}

// answersAlike reports whether a policy the change leaves alone answers a session's request the same
// before the change and after it: the profile stays on its credential, and the policy reads no attribute
// of the profile that the change moves. Those are its credential's, with the tier the profile sets for
// itself in place of the credential's. before and after hold that one profile and its credential.
func answersAlike(row policyrev.PolicyRow, before, after policyrev.Rows) bool {
	parsed, err := cedarpolicy.ParsePolicyUnchecked(row.ID, row.Text)
	was, now := before.Credentials[0], after.Credentials[0]
	was.Attributes.Tier = cmp.Or(before.Profiles[0].Tier, was.Attributes.Tier)
	now.Attributes.Tier = cmp.Or(after.Profiles[0].Tier, now.Attributes.Tier)
	return err == nil && was.Name == now.Name && !parsed.ReadsMoved(was.Attributes, now.Attributes)
}

// applied is which of some policies apply to one session's request for one repository: whether one that
// permits does, and whether one that forbids does.
type applied struct{ permit, forbid bool }

// ways is every way the policies can apply to a recorded request for one of its repositories. Where told,
// the record was decided under them with the answer was. That answer names every policy that applied to
// any of the repositories, except a permit where the request was refused. several is whether there is more
// than one, so that a policy it names need not have applied to this one.
func ways(policies map[string]string, was ghrequest.Outcome, told, several bool) []applied {
	named := was.Policies
	if was.Refusal != nil {
		named = was.Refusal.Policies
	}
	var may, must applied
	for id, effect := range policies {
		names := told && slices.Contains(named, id)
		if effect == "permit" {
			may.permit = may.permit || names || !told || !was.Allowed
			must.permit = must.permit || names && !several
		} else {
			may.forbid = may.forbid || names || !told
			must.forbid = must.forbid || names && !several
		}
	}
	every := []applied{{}, {permit: true}, {forbid: true}, {permit: true, forbid: true}}
	return slices.DeleteFunc(every, func(way applied) bool {
		return way.permit && !may.permit || !way.permit && must.permit || way.forbid && !may.forbid || !way.forbid && must.forbid
	})
}

// allows is whether a request is allowed for one repository where steady is its answer by the policies
// that turn on nothing of its session, and others apply beside them.
func allows(steady ghrequest.Outcome, others ...applied) bool {
	permitted := steady.Allowed
	for _, other := range others {
		if other.forbid {
			return false
		}
		permitted = permitted || other.permit
	}
	return permitted && (steady.Allowed || steady.Refusal != nil && steady.Refusal.Reason == "none")
}

// unsure reports whether a replay can be wrong about what the change does, because it asks as a session
// with none of these facts. was and would are its answers before the change and after it. known is whether
// the record was decided on the policy before the change, and so says which of its policies applied.
// decide is the request's answer by one set of policies for some of its repositories.
//
// The policies the change writes, edits or removes and those it leaves alone are weighed together, since
// either can hide what the other does: a permit for a service that the change adds is refused on both
// sides, and so is one that stood behind a forbid that the change lifts. The replay is unsure where some
// session that the record can be of is answered otherwise than it says, and the change alters the answer
// of that session or of the replay's. A change that decides alike for every such session is compared.
//
// A restricted member is refused on both sides, and no record says who is one. That hides nothing: the
// replay can only list a change that does not reach them.
func (s sessionPolicies) unsure(of sessionRecord, repositories []string, was, would ghrequest.Outcome, known bool, decide func(at *cedarpolicy.Snapshot, repositories []string) ghrequest.Outcome) (bool, error) {
	use, err := s.over(of)
	if use == nil || err != nil {
		return false, err
	}
	told := known && (was.Refusal == nil || was.Refusal.Reason != "error")
	each := slices.Collect(slices.Chunk(repositories, 1))
	if len(each) == 0 {
		each = [][]string{nil}
	}
	// can is each pair of answers, before the change and after it, that a session of the record can get.
	// A request is allowed where it is for every one of its repositories, and a policy can apply to one
	// of them alone.
	type answers struct{ before, after bool }
	can := map[answers]bool{{true, true}: true}
	for _, repository := range each {
		before, after := decide(use.steady[0], repository), decide(use.steady[1], repository)
		with := map[answers]bool{}
		for _, kept := range ways(use.kept, was, told, len(each) > 1) {
			for _, removed := range ways(use.removed, was, told, len(each) > 1) {
				for _, added := range ways(use.added, was, false, false) {
					for others := range can {
						with[answers{others.before && allows(before, kept, removed), others.after && allows(after, kept, added)}] = true
					}
				}
			}
		}
		can = with
	}
	replayed := answers{was.Allowed, would.Allowed}
	for session := range can {
		if known && session.before != was.Allowed {
			continue
		}
		if session != replayed && (session.before != session.after || replayed.before != replayed.after) {
			return true, nil
		}
	}
	return false, nil
}

// uncomparedCase is the cases of one name that were not compared for one reason. what is what each
// of them is: a session, a grant or a recorded request.
type uncomparedCase struct{ name, what, why string }

// uncompared is how many cases there are of each. A name can have thousands, and each says the same.
type uncompared map[uncomparedCase]int

func (u uncompared) report() notCompared {
	n, names := notCompared{Cases: []string{}}, map[string]bool{}
	for c, count := range u {
		what := c.what
		if count != 1 {
			what += "s"
		}
		n.Count += count
		n.Cases = append(n.Cases, c.name+", "+strconv.Itoa(count)+" "+what+": "+c.why)
		names[c.name] = true
	}
	n.Names = len(names)
	slices.Sort(n.Cases)
	return n
}

// grantCases is each case of the request records of the window and of every live grant for one of
// the names, decided as the principal its permits name: the requester of its enrollment, built by
// the one function every release of a credential is built by (requests.(*Machine).requester, through
// Service.RequesterOf). An enrollment's stored owner is another string for a pod and carries
// neither the person, the service, the withheld names nor the restriction, so it is not asked
// about here.
//
// It is the one place in the write path that reads a table of its own.
func (s *Service) grantCases(ctx context.Context, since time.Time, p *proposal, names map[string]bool) ([]grantCase, uncompared, error) {
	if s.RequesterOf == nil {
		return nil, nil, errors.New("the dry run cannot say whom a session asks as, so it compares nothing")
	}
	const asked = `rs.name, coalesce(rs.target_account, ''), rs.target_repositories, rs.github_app_field,
			coalesce(r.lifetime_seconds, 0), r.lifetime_seconds is null`
	rows, err := s.Store.Pool.Query(ctx, `select distinct r.enrollment_id, `+asked+`
		from request_secrets rs
		join requests r on r.id = rs.request_id
		where r.created_at >= $1 and rs.name = any($2)
		union
		select distinct g.enrollment_id, `+asked+`
		from grants g
		join requests r on r.id = g.request_id
		join request_secrets rs on rs.request_id = r.id
		where g.revoked_at is null and (g.expires_at is null or g.expires_at > clock_timestamp()) and rs.name = any($2)
		order by 1, 2, 3, 4, 5, 6, 7`, since, slices.Collect(maps.Keys(names)))
	if err != nil {
		return nil, nil, fmt.Errorf("read the names the dry run replays: %w", err)
	}
	defer rows.Close()
	var read []enrollmentCase
	for rows.Next() {
		var c enrollmentCase
		if err := rows.Scan(&c.Enrollment, &c.Name, &c.Token.Narrowed.Account, &c.Token.Narrowed.Repositories, &c.Token.Handed, &c.Lifetime, &c.Session); err != nil {
			return nil, nil, err
		}
		read = append(read, c)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	cases, unread := s.casesOf(ctx, read, p)
	return cases, unread, nil
}

// casesOf is each distinct case (caseKey) of read, and, in unread, each one whose requester cannot be
// read, with why. Such a case is never dropped: a report without it would read as clean about somebody
// it never asked about.
//
// The enrollments are read together, each once for all its names. Its project facts cover the
// credential of each name on both sides of the change, since a change can move the credential to
// another project. Where they cannot be read, a case on a credential of no project is compared all
// the same: it needs none.
func (s *Service) casesOf(ctx context.Context, read []enrollmentCase, p *proposal) (cases []grantCase, unread uncompared) {
	before, after := rowIndex(p.base), rowIndex(p.next)
	sidesOf := func(name string) [2]policyrev.CredentialAttributes {
		now, _ := before.credentialOf(name)
		then, _ := after.credentialOf(name)
		return [2]policyrev.CredentialAttributes{now, then}
	}
	sessions := map[string][]policyrev.CredentialAttributes{}
	for _, c := range read {
		limited := sessions[c.Enrollment]
		for _, credential := range sidesOf(c.Name) {
			if projectLimited(credential) {
				limited = append(limited, credential)
			}
		}
		sessions[c.Enrollment] = limited
	}
	requesters, refused := s.RequesterOf(ctx, sessions)
	distinct := map[caseKey]grantCase{}
	unread = uncompared{}
	counted := map[[2]string]bool{}
	for _, c := range read {
		sides := sidesOf(c.Name)
		requester, known := requesters[c.Enrollment]
		if why := refused[c.Enrollment]; why != nil && (!known || projectLimited(sides[0]) || projectLimited(sides[1])) {
			// A session that asked for one name over two lifetimes is one case here.
			if asked := [2]string{c.Enrollment, c.Name}; !counted[asked] {
				counted[asked] = true
				unread[uncomparedCase{c.Name, "session", why.Error()}]++
			}
			continue
		}
		found := grantCase{
			Requester: requester, Principal: cmp.Or(requester.Holder, record.CanonicalLogin(requester.Operator)),
			Name: c.Name, Token: c.Token, Lifetime: policy.Lifetime{Seconds: int(c.Lifetime), Session: c.Session},
		}
		key := caseKey{
			principal: found.Principal, service: requester.Service, name: found.Name, lifetime: found.Lifetime,
			target: c.Token.Narrowed.String(), handed: c.Token.Handed,
			restricted: requester.Restricted, listsPrivate: requester.ListsPrivate(),
			withheld: [2]bool{p.current.Withholds(requester, c.Name), p.snapshot.Withholds(requester, c.Name)},
		}
		for i, credential := range sides {
			key.inProject[i] = slices.Contains(requester.Projects, credential.Project)
		}
		distinct[key] = found
	}
	return slices.Collect(maps.Values(distinct)), unread
}
