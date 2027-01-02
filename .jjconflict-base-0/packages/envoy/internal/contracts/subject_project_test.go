package contracts

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
)

type subjectProjectFixture struct {
	PrivateSubjects []struct {
		Subject string `json:"subject"`
		Project string `json:"project"`
		Public  string `json:"public"`
	} `json:"privateSubjects"`
	RecordSubjects []struct {
		Subject string `json:"subject"`
		Project string `json:"project"`
		Issue   string `json:"issue"`
		Type    string `json:"type"`
	} `json:"recordSubjects"`
	PrivateRecordFilters []struct {
		Topic  string `json:"topic"`
		Filter string `json:"filter"`
	} `json:"privateRecordFilters"`
	Families []string `json:"families"`
	Builders []struct {
		Fn   string   `json:"fn"`
		Args []string `json:"args"`
		Want string   `json:"want"`
	} `json:"builders"`
	IssueProject []struct {
		Key     string `json:"key"`
		Project string `json:"project"`
		OK      bool   `json:"ok"`
	} `json:"issueProject"`
	RoleProject []struct {
		Role    string `json:"role"`
		Project string `json:"project"`
	} `json:"roleProject"`
	SubjectProject []struct {
		Subject string `json:"subject"`
		Project string `json:"project"`
		Repo    string `json:"repo"`
		OK      bool   `json:"ok"`
	} `json:"subjectProject"`
	PerSessionForm []struct {
		Subject string             `json:"subject"`
		Prefix  bool               `json:"prefix"`
		Kind    PerSessionFormKind `json:"kind"`
		Session string             `json:"session"`
	} `json:"perSessionForm"`
	PerSessionFormBound []struct {
		Fill    string             `json:"fill"`
		Repeat  int                `json:"repeat"`
		Bytes   int                `json:"bytes"`
		Kind    PerSessionFormKind `json:"kind"`
		Session string             `json:"session"`
	} `json:"perSessionFormBound"`
	PerSessionFormSessionBound []struct {
		Subject string             `json:"subject"`
		Fill    string             `json:"fill"`
		Repeat  int                `json:"repeat"`
		Kind    PerSessionFormKind `json:"kind"`
	} `json:"perSessionFormSessionBound"`
	CanonicalTopic []struct {
		Topic     string `json:"topic"`
		Canonical string `json:"canonical"`
		Legacy    bool   `json:"legacy"`
	} `json:"canonicalTopic"`
	LegacyTwin []struct {
		Canonical string  `json:"canonical"`
		Twin      *string `json:"twin"`
	} `json:"legacyTwin"`
	CanonicalRole []struct {
		Role    string `json:"role"`
		Project string `json:"project"`
		Name    string `json:"name"`
		Legacy  bool   `json:"legacy"`
	} `json:"canonicalRole"`
	TopicForms []struct {
		Topic string   `json:"topic"`
		Forms []string `json:"forms"`
	} `json:"topicForms"`
	RoleClaimKey []struct {
		Project string `json:"project"`
		Role    string `json:"role"`
		Key     string `json:"key"`
	} `json:"roleClaimKey"`
	IssueEventKey []struct {
		Subject string `json:"subject"`
		Key     string `json:"key"`
		Legacy  bool   `json:"legacy"`
		OK      bool   `json:"ok"`
	} `json:"issueEventKey"`
	ClaimProject []struct {
		Role      string `json:"role"`
		Requested string `json:"requested"`
		Project   string `json:"project"`
		Error     bool   `json:"error"`
	} `json:"claimProject"`
}

func readSubjectProjectFixture(t *testing.T) subjectProjectFixture {
	t.Helper()
	raw, err := os.ReadFile("../../../contracts/fixtures/subject-project.json")
	if err != nil {
		t.Fatalf("read the shared cases: %v", err)
	}
	var fixture subjectProjectFixture
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("read the shared cases: %v", err)
	}
	for section, count := range map[string][2]int{
		"builders":                   {len(fixture.Builders), 7},
		"issueProject":               {len(fixture.IssueProject), 8},
		"roleProject":                {len(fixture.RoleProject), 10},
		"subjectProject":             {len(fixture.SubjectProject), 85},
		"perSessionForm":             {len(fixture.PerSessionForm), 43},
		"perSessionFormBound":        {len(fixture.PerSessionFormBound), 4},
		"perSessionFormSessionBound": {len(fixture.PerSessionFormSessionBound), 8},
		"canonicalTopic":             {len(fixture.CanonicalTopic), 23},
		"legacyTwin":                 {len(fixture.LegacyTwin), 20},
		"canonicalRole":              {len(fixture.CanonicalRole), 8},
		"topicForms":                 {len(fixture.TopicForms), 7},
		"roleClaimKey":               {len(fixture.RoleClaimKey), 9},
		"issueEventKey":              {len(fixture.IssueEventKey), 13},
		"claimProject":               {len(fixture.ClaimProject), 12},
	} {
		if count[0] < count[1] {
			t.Fatalf("the shared cases' %s section holds %d rows, want at least %d", section, count[0], count[1])
		}
	}
	forms := map[string]bool{}
	for _, row := range fixture.PerSessionForm {
		switch {
		case row.Kind != "":
			forms["of the "+string(row.Kind)+" form"] = true
		case row.Prefix:
			forms["under a form's prefix that names no session"] = true
		default:
			forms["outside every form's prefix"] = true
		}
	}
	for _, want := range []string{"of the dispatch form", "of the merge_state form", "of the broker_wake form", "of the notice form", "under a form's prefix that names no session", "outside every form's prefix"} {
		if !forms[want] {
			t.Fatalf("the shared cases' perSessionForm section holds no row %s", want)
		}
	}
	names := map[bool]bool{}
	for _, row := range fixture.PerSessionFormBound {
		names[row.Kind != ""] = true
	}
	if !names[true] || !names[false] {
		t.Fatalf("the shared cases' perSessionFormBound section holds a row that names a session: %t, one that names none: %t; want both", names[true], names[false])
	}
	bounded := map[PerSessionFormKind]bool{}
	for _, row := range fixture.PerSessionFormSessionBound {
		bounded[row.Kind] = true
	}
	for _, kind := range []PerSessionFormKind{PerSessionFormDispatch, PerSessionFormMergeState, PerSessionFormBrokerWake, PerSessionFormNotice, ""} {
		if !bounded[kind] {
			t.Fatalf("the shared cases' perSessionFormSessionBound section holds no row of kind %q", kind)
		}
	}
	return fixture
}

func TestTheGeneratedBuildersWriteTheSharedFixturesNames(t *testing.T) {
	t.Parallel()
	builders := map[string]func(args []string) string{
		"dispatchIssueSubject":    func(args []string) string { return DispatchIssueSubject(args[0], args[1], args[2]) },
		"dispatchRecordSubject":   func(args []string) string { return DispatchRecordSubject(args[0], args[1], args[2]) },
		"dispatchDocumentSubject": func(args []string) string { return DispatchDocumentSubject(args[0], args[1], args[2]) },
		"dispatchProjectSubject":  func(args []string) string { return DispatchProjectSubject(args[0], args[1]) },
		"roleTopic":               func(args []string) string { return RoleTopic(args[0]) },
		"keptRoleSubject":         func(args []string) string { return KeptRoleSubject(args[0]) },
		"githubCIRepairSubject":   func(args []string) string { return GithubCIRepairSubject(args[0], args[1]) },
		"githubFilter":            func(args []string) string { return GithubFilter(args[0]) },
		"agentSubject":            func(args []string) string { return AgentSubject(args[0], args[1]) },
		"legacyAgentSubject":      func(args []string) string { return LegacyAgentSubject(args[0]) },
		"roleSubject":             func(args []string) string { return RoleSubject(args[0], args[1]) },
		"legionWakeSubject":       func(args []string) string { return LegionWakeSubject(args[0]) },
		"legionStateSubject":      func(args []string) string { return LegionStateSubject(args[0]) },
		"legionWorkerSubject":     func(args []string) string { return LegionWorkerSubject(args[0]) },
		"mergeBotRunSubject":      func(args []string) string { return MergeBotRunSubject(args[0], args[1]) },
	}
	for _, row := range readSubjectProjectFixture(t).Builders {
		build, ok := builders[row.Fn]
		if !ok {
			t.Errorf("the shared cases name a builder, %s, with no Go twin", row.Fn)
			continue
		}
		if got := build(row.Args); got != row.Want {
			t.Errorf("%s(%q) = %q, want %q", row.Fn, row.Args, got, row.Want)
		}
	}
}

func TestAnIssueKeyNamesItsProject(t *testing.T) {
	t.Parallel()
	for _, row := range readSubjectProjectFixture(t).IssueProject {
		if project, ok := IssueProject(row.Key); project != row.Project || ok != row.OK {
			t.Errorf("IssueProject(%q) = %q, %v; want %q, %v", row.Key, project, ok, row.Project, row.OK)
		}
	}
}

func TestALegionRoleNamesItsTokensProject(t *testing.T) {
	t.Parallel()
	for _, row := range readSubjectProjectFixture(t).RoleProject {
		if got := RoleProject(row.Role); got != row.Project {
			t.Errorf("RoleProject(%q) = %q, want %q", row.Role, got, row.Project)
		}
	}
}

func TestEachFamilysNameIsReadForItsProject(t *testing.T) {
	t.Parallel()
	for _, row := range readSubjectProjectFixture(t).SubjectProject {
		project, repo, ok := SubjectProject(row.Subject)
		if project != row.Project || repo != row.Repo || ok != row.OK {
			t.Errorf("SubjectProject(%q) = %q, %q, %v; want %q, %q, %v", row.Subject, project, repo, ok, row.Project, row.Repo, row.OK)
		}
	}
}

// A stored notice to a project's daemon, notifications.envoy.kept.daemon.<PROJECT>.<role>, names
// its project as the token after daemon. and by nothing else. The shared table holds names of the
// family that name a project, each the very token after daemon., and names that name none: a
// missing project token, NoProject and a wildcard, one of them beside a role whose own name gives
// a project (RoleProject), which the reader must not take. Each reads as the table says.
//
// It fails if the kept row stops reading the daemon family (the rows naming INFRA and PRIV then
// read as no project), and if it reads a name without a project token from its role (the row
// without one then reads as INFRA).
func TestTheKeptDaemonFamilyNamesItsProject(t *testing.T) {
	t.Parallel()
	const family = "notifications.envoy.kept.daemon."
	named, unnamed, roleWouldName := 0, 0, 0
	for _, row := range readSubjectProjectFixture(t).SubjectProject {
		rest, ok := strings.CutPrefix(row.Subject, family)
		if !ok {
			continue
		}
		if project, repo, read := SubjectProject(row.Subject); project != row.Project || repo != row.Repo || read != row.OK {
			t.Errorf("SubjectProject(%q) = %q, %q, %v; want %q, %q, %v", row.Subject, project, repo, read, row.Project, row.Repo, row.OK)
		}
		tokens := strings.Split(rest, ".")
		if row.Project != NoProject {
			named++
			if len(tokens) < 2 || tokens[0] != row.Project {
				t.Errorf("the shared table reads %q as project %q, which is not the token after %s", row.Subject, row.Project, family)
			}
			continue
		}
		unnamed++
		if RoleProject(tokens[len(tokens)-1]) != NoProject {
			roleWouldName++
		}
	}
	if named < 2 || unnamed < 3 || roleWouldName < 1 {
		t.Fatalf("the shared table holds %d names of %s that name a project, %d that name none and %d of those beside a role that names one; want at least 2, 3 and 1",
			named, family, unnamed, roleWouldName)
	}
}

func TestAnOldFormTopicReadsAsItsNewForm(t *testing.T) {
	t.Parallel()
	fixture := readSubjectProjectFixture(t)
	for _, row := range fixture.CanonicalTopic {
		canonical, legacy := CanonicalTopic(row.Topic)
		if canonical != row.Canonical || legacy != row.Legacy {
			t.Errorf("CanonicalTopic(%q) = %q, %v; want %q, %v", row.Topic, canonical, legacy, row.Canonical, row.Legacy)
		}
		if row.Legacy {
			if twin, ok := LegacyTwin(row.Canonical); !ok || twin != row.Topic {
				t.Errorf("LegacyTwin(%q) = %q, %v; want %q, true", row.Canonical, twin, ok, row.Topic)
			}
		}
	}
}

func TestANewFormTopicNamesItsOldForm(t *testing.T) {
	t.Parallel()
	for _, row := range readSubjectProjectFixture(t).LegacyTwin {
		twin, ok := LegacyTwin(row.Canonical)
		want := ""
		if row.Twin != nil {
			want = *row.Twin
		}
		if twin != want || ok != (row.Twin != nil) {
			t.Errorf("LegacyTwin(%q) = %q, %v; want %q, %v", row.Canonical, twin, ok, want, row.Twin != nil)
		}
	}
}

func TestAClaimedRoleReadsInEitherForm(t *testing.T) {
	t.Parallel()
	for _, row := range readSubjectProjectFixture(t).CanonicalRole {
		project, name, legacy := CanonicalRole(row.Role)
		if project != row.Project || name != row.Name || legacy != row.Legacy {
			t.Errorf("CanonicalRole(%q) = %q, %q, %v; want %q, %q, %v", row.Role, project, name, legacy, row.Project, row.Name, row.Legacy)
		}
	}
}

func TestATopicsFormsAreItselfAndItsOtherForm(t *testing.T) {
	t.Parallel()
	for _, row := range readSubjectProjectFixture(t).TopicForms {
		if got := TopicForms(row.Topic); !slices.Equal(got, row.Forms) {
			t.Errorf("TopicForms(%q) = %q, want %q", row.Topic, got, row.Forms)
		}
	}
}

func TestARoleClaimIsKeyedByItsBareNameUnlessItsProjectDiffers(t *testing.T) {
	t.Parallel()
	for _, row := range readSubjectProjectFixture(t).RoleClaimKey {
		if got := RoleClaimKey(row.Project, row.Role); got != row.Key {
			t.Errorf("RoleClaimKey(%q, %q) = %q, want %q", row.Project, row.Role, got, row.Key)
		}
		if project, role := ParseRoleClaimKey(row.Key); project != row.Project || role != row.Role {
			t.Errorf("ParseRoleClaimKey(%q) = %q, %q; want %q, %q", row.Key, project, role, row.Project, row.Role)
		}
	}
}

func TestAnIssueEventNamesItsKeyInEitherForm(t *testing.T) {
	t.Parallel()
	for _, row := range readSubjectProjectFixture(t).IssueEventKey {
		key, legacy, ok := IssueEventKey(row.Subject)
		if key != row.Key || legacy != row.Legacy || ok != row.OK {
			t.Errorf("IssueEventKey(%q) = %q, %v, %v; want %q, %v, %v", row.Subject, key, legacy, ok, row.Key, row.Legacy, row.OK)
		}
	}
}

func TestAClaimsProjectIsItsRolesOrTheOneItAsksFor(t *testing.T) {
	t.Parallel()
	for _, row := range readSubjectProjectFixture(t).ClaimProject {
		project, err := ClaimProject(row.Role, row.Requested)
		if row.Error {
			if err == nil {
				t.Errorf("ClaimProject(%q, %q) = %q, nil; want an error", row.Role, row.Requested, project)
			}
			continue
		}
		if err != nil || project != row.Project {
			t.Errorf("ClaimProject(%q, %q) = %q, %v; want %q", row.Role, row.Requested, project, err, row.Project)
		}
	}
}

func TestEverySubjectProjectFamilyIsAPrefixAndWildcardOrALiteralSubject(t *testing.T) {
	t.Parallel()
	families := SubjectProjectFamilies()
	if want := readSubjectProjectFixture(t).Families; !slices.Equal(families, want) {
		t.Fatalf("SubjectProjectFamilies = %q, want the shared cases' %q", families, want)
	}
	for _, family := range families {
		prefix, wildcard := strings.CutSuffix(family, ">")
		switch {
		case len(family) < len("notifications.x.>"):
			t.Errorf("family %q is shorter than any family's pattern", family)
		case wildcard && !strings.HasSuffix(prefix, "."):
			t.Errorf("family %q is not a literal prefix followed by .>", family)
		case strings.ContainsAny(prefix, "*>") || strings.Contains(family, ".."):
			t.Errorf("family %q holds a wildcard or an empty token before its end", family)
		}
	}
}

func TestPublicSpellingsAreTheFormsOfAPrivateEventAndThePublicNameAlone(t *testing.T) {
	t.Parallel()
	const issue, record = "notifications.dispatch.issue.PRIV.PRIV-1.comment.created", "notifications.dispatch.record.PRIV.PRIV-1.plan.recorded"
	for name, want := range map[string][]string{
		"private.PRIV." + issue:  {issue, "notifications.dispatch.issue.PRIV-1.comment.created"},
		"private.PRIV." + record: {record},
		issue:                    {issue},
		"private.>":              {"private.>"},
	} {
		if got := PublicSpellings(name); !slices.Equal(got, want) {
			t.Errorf("PublicSpellings(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestPrivateRecordSubjectContracts(t *testing.T) {
	t.Parallel()
	fixture := readSubjectProjectFixture(t)
	for _, row := range fixture.PrivateSubjects {
		project, subject, ok := SplitPrivate(row.Subject)
		if project != row.Project || subject != row.Public || ok != (row.Project != "") {
			t.Errorf("SplitPrivate(%q) = %q, %q, %v; want %q, %q", row.Subject, project, subject, ok, row.Project, row.Public)
		}
		want := row.Public
		if want == "" {
			want = row.Subject
		}
		if got := PublicForm(row.Subject); got != want {
			t.Errorf("PublicForm(%q) = %q, want %q", row.Subject, got, want)
		}
		if got := TopicForms(row.Subject); !slices.Equal(got, []string{row.Subject}) {
			t.Errorf("private routing became a topic synonym: %q", got)
		}
		if row.Project != "" && PrivateSubject(row.Project, row.Public) != row.Subject {
			t.Errorf("PrivateSubject(%q, %q) did not rebuild %q", row.Project, row.Public, row.Subject)
		}
	}
	for _, row := range fixture.RecordSubjects {
		project, issue, typ, ok := DispatchRecordSubjectParts(row.Subject)
		if project != row.Project || issue != row.Issue || typ != row.Type || ok != (row.Project != "") {
			t.Errorf("DispatchRecordSubjectParts(%q) = %q, %q, %q, %v; want %q, %q, %q", row.Subject, project, issue, typ, ok, row.Project, row.Issue, row.Type)
		}
	}
	for _, row := range fixture.PrivateRecordFilters {
		filter, ok := PrivateRecordFilter(row.Topic)
		if filter != row.Filter || ok != (row.Filter != "") {
			t.Errorf("PrivateRecordFilter(%q) = %q, %v; want %q", row.Topic, filter, ok, row.Filter)
		}
	}
}

//nolint:paralleltest // testing.AllocsPerRun refuses a parallel test
func TestRepeatedWrappersReadAsOneAtTheSameCost(t *testing.T) {
	type reading struct {
		Project, Repo, Canonical, Filter, Twin string
		Known, Legacy, Filters, HasTwin        bool
	}
	read := func(wrapper string, wraps int, topic string) (r reading) {
		lead := strings.Repeat(wrapper, wraps)
		r.Project, r.Repo, r.Known = SubjectProject(lead + topic)
		r.Canonical, r.Legacy = CanonicalTopic(lead + topic)
		r.Filter, r.Filters = LegacyIssueFilter(lead + topic)
		r.Twin, r.HasTwin = LegacyTwin(lead + topic)
		for _, name := range []*string{&r.Canonical, &r.Filter, &r.Twin} {
			*name = strings.TrimPrefix(*name, lead)
		}
		return r
	}
	topics := []string{
		"notifications.dispatch.issue.INFRA-1.commented", "notifications.dispatch.issue.INFRA.INFRA-1.commented",
		"notifications.dispatch.issue.*.commented", "notifications.agent.ses_a", "notifications.agent.INFRA.ses_a",
		"notifications.role.legion-infra-reviewer", "notifications.github.sjawhar.legion.pull.1",
		"notifications.envoy.kept.role.reviewer", "notifications.team.deploys", "envoy.other", "notifications.", "",
		"private.PRIV.notifications.dispatch.record.PRIV.PRIV-7.plan.recorded", "private.INFRA.notifications.dispatch.record.PRIV.PRIV-7.plan.recorded",
	}
	for _, wrapper := range []string{"notifications.envoy.exceptions.", "private.PRIV.notifications.envoy.exceptions."} {
		for _, topic := range topics {
			want := read(wrapper, 1, topic)
			allowed := testing.AllocsPerRun(5, func() { read(wrapper, 1, topic) }) + 10
			for _, wraps := range []int{2, 3, 2000} {
				if got := read(wrapper, wraps, topic); got != want {
					t.Errorf("%q behind %d times %q reads as %+v, and as %+v behind one", topic, wraps, wrapper, got, want)
				}
				if took := testing.AllocsPerRun(5, func() { read(wrapper, wraps, topic) }); took > allowed {
					t.Errorf("%q behind %d times %q takes %v allocations, more than %v", topic, wraps, wrapper, took, allowed)
				}
			}
		}
	}
}

func TestVisibilityEventFamilies(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		subject string
		want    EventFamily
	}{
		{"notifications.github.acme.widgets.push", GithubEvents},
		{"notifications.github._._.merge_state.ses_a.acme.widgets.7", GithubEvents},
		{"notifications.slack.t1.c1.message", SlackEvents},
		{"private.PRIV.notifications.slack.t1.c1.message", SlackEvents},
		{"notifications.slack.", ChannelEvents},
		{"notifications.team.standup", ChannelEvents},
		{"notifications.ghostwispr.m1.ready", ChannelEvents},
		{"notifications.whatsapp.p1.j1.message", OtherEvents},
		{"notifications.unknown.event", OtherEvents},
		{"notifications.agent.ses_a", OtherEvents},
		{"notifications.dispatch.issue.INFRA.INFRA-1.issue.updated", OtherEvents},
		{"notifications.githubish.acme.widgets", OtherEvents},
		{"notifications.slackish.t1.c1", OtherEvents},
		{"", OtherEvents},
	} {
		if got := VisibilityEventFamily(row.subject); got != row.want {
			t.Errorf("subject %q has family %d, want %d", row.subject, got, row.want)
		}
	}
}
