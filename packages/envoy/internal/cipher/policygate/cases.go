package policygate

import (
	"context"
	"encoding/json"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

type gateGroupReader interface {
	Want([]string)
	ReadAll(context.Context)
	WaitReads(context.Context)
	Members(string) ([]string, bool)
}

// comparedGroups is every group this gate's comparison consults: the ones a converted policy
// names, the owner table's, the App secrets' owner and requester paths, the persons group and the
// rosters'. readGroups blocks on these when it cannot read them, and controlGroupAddress avoids
// them when it picks the witness's owner group. One derivation, so the two cannot drift apart:
// they were computed twice by rules that already differed. The result is sorted and holds each
// group once, which readableGroups and readGroups' searches of it read it as.
func comparedGroups(in Inputs, policyGroups []string) []string {
	var compared []string
	for _, name := range policyGroups {
		if address, ok := record.GroupOf(name); ok {
			compared = append(compared, address)
		}
	}
	for name, owner := range in.Owners {
		if group, ok := record.GroupOf(policy.CanonicalConversionOwner(owner)); ok && policy.ActsAsGitHubApp(in.Sources[name].Type()) {
			compared = append(compared, group)
		}
	}
	// A nil Set is the fixture the control witness builds against, which names no secret.
	if in.Set != nil {
		for _, secret := range in.Set.Secrets {
			if !policy.ActsAsGitHubApp(secret.Type()) {
				continue
			}
			if group, ok := record.GroupOf(secret.Owner); ok {
				compared = append(compared, group)
			}
			_, _, listed := policy.SplitRequesters(secret.Requesters)
			for _, entry := range listed {
				if group, ok := record.GroupOf(entry); ok {
					compared = append(compared, group)
				}
			}
		}
	}
	if in.PersonGroup != "" {
		compared = append(compared, in.PersonGroup)
	}
	compared = append(compared, in.RosterGroups...)
	slices.Sort(compared)
	return slices.Compact(compared)
}

// readableGroups is every group this gate reads: the ones its comparison consults (compared) and
// the ones the applied set names, sorted and each once. readGroups reads them, and
// controlGroupAddress avoids them when it picks the witness's owner group, from this one
// derivation rather than from two that can drift.
func readableGroups(in Inputs, compared []string) []string {
	names := slices.Clone(compared)
	if in.Set != nil {
		names = append(names, in.Set.GroupNames()...)
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// readGroups reads every group the serving broker reads, so that the gate's reader holds what
// Current's reload holds. A group the comparison consults is reported as unknown when it cannot
// be read, and blocks. A group that only a secret of another kind names is read for that parity
// alone and no comparison asks about it, so it does not block — but an unread one is still
// recorded, because the members it would have supplied are principals of this comparison and are
// now absent from it.
func readGroups(ctx context.Context, in Inputs, policyGroups []string, report *Report) []string {
	compared := comparedGroups(in, policyGroups)
	names := readableGroups(in, compared)
	reader, ok := in.Groups.(gateGroupReader)
	if !ok {
		// With no directory the gate reads no membership at all, so a group a comparison
		// consults is as unknown here as one whose read failed below.
		report.Sources["groups"] = 0
		for _, name := range names {
			_, consulted := slices.BinarySearch(compared, name)
			report.unreadGroup(name, consulted)
		}
		return nil
	}
	reader.Want(names)
	reader.ReadAll(ctx)
	reader.WaitReads(ctx)
	var people []string
	for _, name := range names {
		members, fresh := reader.Members(name)
		if !fresh {
			_, consulted := slices.BinarySearch(compared, name)
			report.unreadGroup(name, consulted)
			continue
		}
		report.Sources["groups"]++
		people = append(people, members...)
	}
	return people
}

// principalKinds are the entity kinds the converter can write to a principal position, and the
// kinds every comparison must place. principalLiteral reads them out of a policy. The
// App-operations gate compares a principal just outside its route for the one kind a caller of
// that route can be, and names each other kind as one it compares nothing of (appOutsiders), so
// a kind added here is a kind that route must place before its run can pass.
//
// It is a var, and not a constant list, because that is what makes the coverage a control rather
// than a claim: TestAppOperationReportsAKindItComparesNothingOf adds a kind no outsider can be
// built for and watches the route report it. A constant deletes that control, and the cases that
// rewrite this cannot take t.Parallel.
var principalKinds = []string{"Person", "Service", "Workload"}

// These are entity literals the converter can write to principal positions, including inside a set.
// Reading JSON strings here keeps the census independent of whether Cedar admits that principal.
var principalLiteral = regexp.MustCompile(`\b(` + strings.Join(principalKinds, "|") + `)::("(?:[^"\\]|\\.)*")`)

type policyPrincipal struct {
	kind, name string
}

func (p policyPrincipal) requester() policy.Requester {
	switch p.kind {
	case "Person":
		return policy.Requester{Holder: "person:" + p.name, Operator: p.name, Person: true}
	case "Service":
		return policy.Requester{Holder: "policy-gate:service:" + p.name, Service: p.name}
	default:
		return policy.Requester{Holder: p.name}
	}
}

func policyPrincipals(rows policyrev.Rows) []policyPrincipal {
	var names []policyPrincipal
	seen := map[policyPrincipal]bool{}
	for _, row := range rows.Policies {
		for _, matches := range principalLiteral.FindAllStringSubmatch(row.Text, -1) {
			uid, err := strconv.Unquote(matches[2])
			if err != nil || uid == "" {
				continue
			}
			kind := matches[1]
			if kind == "Person" {
				uid = record.CanonicalLogin(uid)
			}
			p := policyPrincipal{kind: kind, name: uid}
			if !seen[p] {
				seen[p] = true
				names = append(names, p)
			}
		}
	}
	return names
}

// principalPopulations names every principal the gate's inputs and the converted policies hold,
// by kind. gatePrincipals compares one of each, and a comparison that needs a principal just
// outside a kind picks it against this same population (gateOutsiders), so the two cannot drift
// apart: they were gathered twice by rules that already differed.
func principalPopulations(in Inputs, rows policyrev.Rows) (people, services, workloads map[string]bool) {
	people, services, workloads = map[string]bool{}, map[string]bool{}, map[string]bool{}
	add := func(kind, value string) {
		if value == "" {
			return
		}
		switch kind {
		case "Person":
			people[record.CanonicalLogin(value)] = true
		case "Service":
			services[value] = true
		case "Workload":
			workloads[value] = true
		}
	}
	addLegacy := func(name string) {
		if _, group := record.GroupOf(name); group || name == policy.OwnerShared {
			return
		}
		if policy.ValidPersonOwner(name) {
			add("Person", name)
		} else {
			add("Service", name)
		}
	}
	for _, s := range in.Set.Secrets {
		if s.Profile == nil || !policy.ActsAsGitHubApp(s.Type()) {
			continue
		}
		addLegacy(s.Owner)
		requesterPeople, requesterServices, _ := policy.SplitRequesters(s.Requesters)
		for _, name := range requesterPeople {
			add("Person", name)
		}
		for _, name := range requesterServices {
			add("Service", name)
		}
	}
	for name, owner := range in.Owners {
		owner = policy.CanonicalConversionOwner(owner)
		if policy.ValidPersonOwner(owner) && policy.ActsAsGitHubApp(in.Sources[name].Type()) {
			add("Person", owner)
		}
	}
	for _, name := range in.RegisteredServices {
		add("Service", name)
	}
	for _, name := range in.Legacy.FieldRequesters {
		addLegacy(name)
	}
	for _, p := range in.Persons {
		add("Person", p)
	}
	for _, p := range in.Principals {
		add("Person", p.Operator)
		add("Service", p.Service)
		if p.Operator == "" && p.Service == "" {
			add("Workload", p.Holder)
		}
	}
	for _, accounts := range in.APIAccounts {
		for _, name := range accounts {
			add("Workload", name)
		}
	}
	for _, p := range policyPrincipals(rows) {
		add(p.kind, p.name)
	}
	return people, services, workloads
}

// gateOutsiders names one principal of each kind (principalKinds) that no input and no converted
// policy names: the person in no group, the unlisted service and the workload no input holds. The
// decisions gate compares all three. The App-operations gate takes the person and the service
// from here, to hold each to what its route's admission does with that kind's spelling, and
// builds its own workload outsiders from the account forms its caller lookup reads
// (appOutsiders), so the workload named here is the decisions gate's alone.
func gateOutsiders(people, services, workloads map[string]bool) map[string]string {
	return map[string]string{
		"Person":   unusedPrincipal("policy-gate-outsider@example.invalid", people),
		"Service":  unusedPrincipal("policy-gate-outsider", services),
		"Workload": unusedPrincipal("policy-gate:outsider", workloads),
	}
}

// projectFacts is r with the state of each of projects, and false where it cannot be read, which report then
// says once for each reason.
func projectFacts(ctx context.Context, in Inputs, r policy.Requester, projects []string, report *Report) (policy.Requester, bool) {
	if in.Projects == nil {
		return r, true
	}
	r, err := in.Projects(ctx, r, projects)
	if err != nil {
		report.missingPopulation("project facts: " + err.Error())
	}
	return r, err == nil
}

// pairedCallers are sessions that act for one of people as a service, for each App where today's rules answer
// the two together as they answer neither alone: one of them owns the App, and its requesters list names the
// other. Without them only a recorded session could show such an answer.
func pairedCallers(in Inputs, people map[string]bool) []policy.Requester {
	var paired []policy.Requester
	for _, name := range slices.Sorted(maps.Keys(in.Set.Secrets)) {
		s := in.Set.Secrets[name]
		if s.Requesters == "" || !policy.ActsAsGitHubApp(s.Type()) {
			continue
		}
		_, services, _ := policy.SplitRequesters(s.Requesters)
		if s.Owner != policy.OwnerShared && !policy.ValidPersonOwner(s.Owner) && !policy.ValidGroupOwner(s.Owner) {
			services = append(services, s.Owner)
		}
		answer := func(person, service string) policy.Decision {
			// The project stands open here. The comparisons ask each caller in every state of it.
			d, err := in.Set.Evaluate(name, policy.Requester{Operator: person, Service: service, ProjectStates: map[string]policy.ProjectState{s.Project: policy.ProjectPublic}})
			if err != nil {
				return policy.Decision{} // The comparisons ask the person alone too, and report it.
			}
			return policy.Decision{Outcome: d.Outcome, Approver: d.Approver}
		}
		for _, person := range slices.Sorted(maps.Keys(people)) {
			for _, service := range services {
				if both := answer(person, service); !reflect.DeepEqual(both, answer(person, "")) && !reflect.DeepEqual(both, answer("", service)) {
					paired = append(paired, policy.Requester{Holder: "policy-gate:session:" + person + "+" + service, Operator: person, Service: service})
				}
			}
		}
	}
	return paired
}

// gatePrincipals is every caller that the comparisons ask as. First come those that the settings, the profiles
// file, the secret store and the conversion give, and the made-up ones: these are the same whatever is
// recorded. Then come the recorded sessions, and whoever only the records name. Each of them is compared, and
// a difference that one of them alone shows is one of the run's.
func gatePrincipals(ctx context.Context, in Inputs, rows policyrev.Rows, report *Report) []policy.Requester {
	people, services, workloads := principalPopulations(in, rows)
	unrecorded := in
	unrecorded.Principals, unrecorded.Persons = nil, in.Persons[in.recordedPersons:]
	knownPeople, knownServices, knownWorkloads := principalPopulations(unrecorded, rows)
	keys := appProjects(in, rows.Credentials)
	projects := slices.Sorted(maps.Keys(keys))
	var principals []policy.Requester
	seen := map[string]bool{}
	resolve := func(r policy.Requester) (policy.Requester, bool) { return projectFacts(ctx, in, r, projects, report) }
	appendKnown := func(p policy.Requester) {
		key := p
		if key.Person && key.Operator != "" {
			// Cedar identifies a person by email, but a workload by its holder.
			key.Holder = ""
		}
		b, err := json.Marshal(key)
		if err != nil {
			panic(err) // All requester fields are strings, booleans, or collections of those.
		}
		k := string(b)
		if !seen[k] {
			seen[k] = true
			principals = append(principals, p)
		}
	}
	appendResolved := func(r policy.Requester) {
		if p, ok := resolve(r); ok {
			appendKnown(p)
		}
	}
	appendNamed := func(people, services, workloads map[string]bool) {
		for _, email := range slices.Sorted(maps.Keys(people)) {
			appendResolved(policyPrincipal{"Person", email}.requester())
			// This session differs from the person's own login only in its Cedar entity kind.
			appendResolved(policy.Requester{Holder: "policy-gate:session:" + email, Operator: email})
		}
		for _, name := range slices.Sorted(maps.Keys(services)) {
			appendResolved(policyPrincipal{"Service", name}.requester())
		}
		for _, name := range slices.Sorted(maps.Keys(workloads)) {
			appendResolved(policyPrincipal{"Workload", name}.requester())
		}
	}
	appendNamed(knownPeople, knownServices, knownWorkloads)
	for _, p := range pairedCallers(in, knownPeople) {
		appendResolved(p)
	}
	report.Sources["named_people"] = Count(len(people))
	report.Sources["named_services"] = Count(len(services))
	report.Sources["named_workloads"] = Count(len(workloads))

	names := gateOutsiders(people, services, workloads)
	person, workload, service := names["Person"], names["Workload"], names["Service"]
	outsiders := []policy.Requester{
		{Holder: "person:" + person, Operator: person, Person: true},
		{Holder: workload},
		{Holder: "policy-gate:unlisted-service", Service: service},
		{Holder: "policy-gate:restricted", Operator: person, Restricted: true},
	}
	outsiderStart := len(principals)
	facts, ok := resolve(policy.Requester{Holder: workload})
	for _, p := range outsiders {
		if !ok {
			break
		}
		p.ProjectStates = facts.ProjectStates
		appendKnown(p)
		if p.Restricted || p.Service != "" || len(projects) == 0 {
			continue
		}
		// A session can name some other private project without naming the App's project.
		marker := privateContext(keys)
		private := make(map[string]policy.ProjectState, len(p.ProjectStates)+1)
		maps.Copy(private, p.ProjectStates)
		private[marker] = policy.ProjectPrivate
		for _, key := range projects {
			for _, variant := range []struct{ hasProject, listsPrivate bool }{{false, true}, {true, false}, {true, true}} {
				q := p
				if variant.hasProject {
					q.Projects = []string{key}
				}
				if variant.listsPrivate {
					q.Named, q.ProjectStates = []string{marker}, private
				}
				appendKnown(q)
			}
		}
	}
	report.Sources["outsiders"] = Count(len(principals) - outsiderStart)
	recordedStart := len(principals)
	for _, p := range in.Principals {
		appendResolved(p)
	}
	onlyRecorded := func(all, known map[string]bool) map[string]bool {
		maps.DeleteFunc(all, func(name string, _ bool) bool { return known[name] })
		return all
	}
	appendNamed(onlyRecorded(people, knownPeople), onlyRecorded(services, knownServices), onlyRecorded(workloads, knownWorkloads))
	report.Sources["recorded callers"] = Count(len(principals) - recordedStart)
	report.Sources["principals"] = Count(len(principals))
	return principals
}

func unusedPrincipal(base string, known map[string]bool) string {
	if !known[base] {
		return base
	}
	name, domain, email := strings.Cut(base, "@")
	for n := 1; ; n++ {
		candidate := name + "-" + strconv.Itoa(n)
		if email {
			candidate += "@" + domain
		}
		if !known[candidate] {
			return candidate
		}
	}
}
