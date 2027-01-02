package signinlog_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/signinlog"
)

const (
	start  = int64(1798848000000)
	second = int64(1000)
	minute = 60 * second
	margin = 30 * time.Second
)

type change func(*signinlog.Line)

func service(program, connection string, at int64, changes ...change) signinlog.Line {
	line := signinlog.Line{At: start + at, Program: program, Release: "legion@1", Connection: connection, Server: "NSERVER", Kind: "service",
		Name: "listener/a", User: "service", Answer: signinlog.Yes, Account: "SERVICES", Rights: "r1", Labels: "l1", Lasts: 600, Level: 1, Took: 5}
	for _, change := range changes {
		change(&line)
	}
	return line
}

func session(program, connection string, at int64, changes ...change) signinlog.Line {
	return service(program, connection, at, append([]change{func(l *signinlog.Line) {
		l.Kind, l.Name, l.Account, l.Path, l.Link, l.List = "session", "session/ses_a", "SESSION", "native", "envoy-path:1", "envoy-list:1"
	}}, changes...)...)
}

func refused(label string, undecided bool) change {
	return func(l *signinlog.Line) {
		*l = signinlog.Line{At: l.At, Program: l.Program, Release: l.Release, Hub: l.Hub, Connection: l.Connection, Server: l.Server, Kind: l.Kind,
			Answer: label, Undecided: undecided, Level: l.Level, Took: l.Took}
	}
}

func overTenMinutes(program string, lines ...signinlog.Line) signinlog.Log {
	ends := []signinlog.Line{service(program, "UFIRST", 0), service(program, "ULAST", 10*minute)}
	return signinlog.Log{Lines: slices.Insert(ends, 1, lines...)}
}

func compare(t *testing.T, cipher, judge signinlog.Log, expected ...signinlog.Who) signinlog.Comparison {
	t.Helper()
	comparison, err := signinlog.Compare(cipher, judge, expected, margin)
	require.NoError(t, err)
	return comparison
}

func fieldsOf(comparison signinlog.Comparison) []string {
	var fields []string
	for _, difference := range comparison.Differences {
		fields = append(fields, strings.Join(difference.Programs[:], " ")+": "+difference.Fields)
	}
	return fields
}

func TestTheComparisonFindsEachDifference(t *testing.T) {
	t.Parallel()
	const at = 5 * minute
	type lines = []signinlog.Line
	cipher := func(build func(string, string, int64, ...change) signinlog.Line, changes ...change) signinlog.Line {
		return build(signinlog.Cipher, "UONE", at, changes...)
	}
	judge := func(build func(string, string, int64, ...change) signinlog.Line, changes ...change) signinlog.Line {
		return build(signinlog.Judge, "UONE", at+20, changes...)
	}
	newRelease := func(l *signinlog.Line) { l.Release = "legion@2" }
	noLabels := func(l *signinlog.Line) { l.Link, l.List = "", "" }
	unread := func(words string) change { return func(l *signinlog.Line) { l.Unread = words } }
	noRights := func(l *signinlog.Line) { l.Unread, l.Rights, l.Labels = "labels", "", "" }
	link := func(label string) change { return func(l *signinlog.Line) { l.Link = label } }
	another := func(program string, after int64, label string) signinlog.Line {
		return session(program, "UANOTHER", at+after, link(label), func(l *signinlog.Line) { l.Name = "session/ses_b" })
	}
	knownSince := func(before int64) signinlog.Line { return session(signinlog.Cipher, "UBEFORE", at-before) }
	knownToJudge := func(before int64) signinlog.Line { return session(signinlog.Judge, "UBEFORE", at-before) }
	listener := signinlog.Row{Name: "listener/a", User: "service"}
	native := signinlog.Row{Name: "session/native"}
	same := func(row signinlog.Row, count int) signinlog.Row { row.Same = count; return row }
	different := func(row signinlog.Row, same int) signinlog.Row { row.Same, row.Different = same, 1; return row }
	undecided := func(row signinlog.Row) signinlog.Row { row.Undecided = 1; return row }
	for name, row := range map[string]struct {
		cipher, judge lines
		want          []signinlog.Row
		fields        []string
		undecided     []signinlog.Undecided
	}{
		"the same":                      {cipher: lines{cipher(service)}, judge: lines{judge(service)}, want: []signinlog.Row{same(listener, 1)}},
		"the same of two releases":      {cipher: lines{cipher(service)}, judge: lines{judge(service, newRelease)}, want: []signinlog.Row{same(listener, 1)}},
		"refused for one reason":        {cipher: lines{cipher(service, refused("no_credential", false))}, judge: lines{judge(service, refused("no_credential", false))}, want: []signinlog.Row{{Refusal: "no_credential", Same: 1}}},
		"lasts 40 seconds less":         {cipher: lines{cipher(service)}, judge: lines{judge(service, func(l *signinlog.Line) { l.Lasts -= 40 })}, want: []signinlog.Row{same(listener, 1)}},
		"lasts 41 seconds less":         {cipher: lines{cipher(service)}, judge: lines{judge(service, func(l *signinlog.Line) { l.Lasts -= 41 })}, want: []signinlog.Row{different(listener, 0)}, fields: []string{"cipher envoy-login: lasts_s"}},
		"lasts 41 seconds more":         {cipher: lines{cipher(service)}, judge: lines{judge(service, func(l *signinlog.Line) { l.Lasts += 41 })}, want: []signinlog.Row{different(listener, 0)}, fields: []string{"cipher envoy-login: lasts_s"}},
		"only Cipher lets it in":        {cipher: lines{cipher(service)}, judge: lines{judge(service, refused("service_unknown", false))}, want: []signinlog.Row{different(listener, 0)}, fields: []string{"cipher envoy-login: answer"}},
		"only the judge lets it in":     {cipher: lines{cipher(service, refused("service_unknown", false))}, judge: lines{judge(service)}, want: []signinlog.Row{different(listener, 0)}, fields: []string{"cipher envoy-login: answer"}},
		"refused for two reasons":       {cipher: lines{cipher(service, refused("no_credential", false))}, judge: lines{judge(service, refused("service_unknown", false))}, want: []signinlog.Row{{Refusal: "no_credential", Different: 1}}, fields: []string{"cipher envoy-login: answer"}},
		"another name":                  {cipher: lines{cipher(service)}, judge: lines{judge(service, func(l *signinlog.Line) { l.Name = "listener/b" })}, want: []signinlog.Row{different(listener, 0)}, fields: []string{"cipher envoy-login: name"}},
		"another user":                  {cipher: lines{cipher(service)}, judge: lines{judge(service, func(l *signinlog.Line) { l.User = "operator" })}, want: []signinlog.Row{different(listener, 0)}, fields: []string{"cipher envoy-login: user"}},
		"another account":               {cipher: lines{cipher(service)}, judge: lines{judge(service, func(l *signinlog.Line) { l.Account = "SESSION" })}, want: []signinlog.Row{different(listener, 0)}, fields: []string{"cipher envoy-login: account"}},
		"other rights of a new release": {cipher: lines{cipher(service)}, judge: lines{judge(service, newRelease, func(l *signinlog.Line) { l.Rights = "r2" })}, want: []signinlog.Row{different(listener, 0)}, fields: []string{"cipher envoy-login: rights"}},
		"other rights and labels":       {cipher: lines{cipher(service)}, judge: lines{judge(service, func(l *signinlog.Line) { l.Rights, l.Labels = "r2", "l2" })}, want: []signinlog.Row{different(listener, 0)}, fields: []string{"cipher envoy-login: rights, labels"}},
		"another path":                  {cipher: lines{cipher(session)}, judge: lines{judge(session, func(l *signinlog.Line) { l.Path = "legacy" })}, want: []signinlog.Row{different(native, 0)}, fields: []string{"cipher envoy-login: path"}},

		"no labels, which are new":             {cipher: lines{cipher(session)}, judge: lines{judge(session, noLabels)}, want: []signinlog.Row{same(native, 1)}},
		"no labels, which are 5 seconds old":   {cipher: lines{knownSince(5 * second), cipher(session)}, judge: lines{knownToJudge(5 * second), judge(session, noLabels)}, want: []signinlog.Row{same(native, 2)}},
		"no labels, which are older":           {cipher: lines{knownSince(5*second + 1), cipher(session)}, judge: lines{knownToJudge(5*second + 1), judge(session, noLabels)}, want: []signinlog.Row{different(native, 1)}, fields: []string{"cipher envoy-login: link, list"}},
		"another link than the old one":        {cipher: lines{knownSince(minute), cipher(session)}, judge: lines{knownToJudge(minute), judge(session, func(l *signinlog.Line) { l.Link = "envoy-path:2" })}, want: []signinlog.Row{different(native, 1)}, fields: []string{"cipher envoy-login: link"}},
		"a list that Cipher has not":           {cipher: lines{knownSince(minute), cipher(session, func(l *signinlog.Line) { l.List = "" })}, judge: lines{knownToJudge(minute), judge(session)}, want: []signinlog.Row{different(native, 1)}, fields: []string{"cipher envoy-login: list"}},
		"a link that Cipher never had":         {cipher: lines{cipher(session)}, judge: lines{judge(session, link("envoy-path:2"))}, want: []signinlog.Row{different(native, 0)}, fields: []string{"cipher envoy-login: link"}},
		"the link of another session":          {cipher: lines{another(signinlog.Cipher, -minute, "envoy-path:2"), cipher(session)}, judge: lines{another(signinlog.Judge, -minute, "envoy-path:2"), judge(session, link("envoy-path:2"))}, want: []signinlog.Row{different(native, 1)}, fields: []string{"cipher envoy-login: link"}},
		"the link of a later session":          {cipher: lines{knownSince(minute), cipher(session), another(signinlog.Cipher, 4*second, "envoy-path:2")}, judge: lines{knownToJudge(minute), judge(session, link("envoy-path:2")), another(signinlog.Judge, 4*second, "envoy-path:2")}, want: []signinlog.Row{different(native, 2)}, fields: []string{"cipher envoy-login: link"}},
		"the session's link before a new one":  {cipher: lines{knownSince(minute), cipher(session, link("envoy-path:2"))}, judge: lines{knownToJudge(minute), judge(session)}, want: []signinlog.Row{same(native, 2)}},
		"no labels, known before this stretch": {cipher: lines{knownSince(at - second), cipher(session)}, judge: lines{judge(session, noLabels)}, want: []signinlog.Row{different(native, 0)}, fields: []string{"cipher envoy-login: link, list"}},

		"the judge is undecided":             {cipher: lines{cipher(service)}, judge: lines{judge(service, refused("budget", true))}, want: []signinlog.Row{undecided(listener)}, undecided: []signinlog.Undecided{{Program: "envoy-login", Label: "budget", Count: 1}}},
		"Cipher is undecided":                {cipher: lines{cipher(service, refused("budget", true))}, judge: lines{judge(service)}, want: []signinlog.Row{undecided(listener)}, undecided: []signinlog.Undecided{{Program: "cipher", Label: "budget", Count: 1}}},
		"both are undecided":                 {cipher: lines{cipher(service, refused("budget", true))}, judge: lines{judge(service, refused("budget", true))}, want: []signinlog.Row{undecided(signinlog.Row{Refusal: "budget"})}, undecided: []signinlog.Undecided{{Program: "cipher", Label: "budget", Count: 1}, {Program: "envoy-login", Label: "budget", Count: 1}}},
		"only the judge names the broker":    {cipher: lines{cipher(service, refused("budget", true))}, judge: lines{judge(service, refused("broker_unreachable", true))}, want: []signinlog.Row{undecided(signinlog.Row{Refusal: "budget"})}, undecided: []signinlog.Undecided{{Program: "cipher", Label: "budget", Count: 1}, {Program: "envoy-login", Label: "broker_unreachable", Count: 1}}},
		"only Cipher names the broker":       {cipher: lines{cipher(service, refused("broker_unreachable", true))}, judge: lines{judge(service, refused("budget", true))}, want: []signinlog.Row{undecided(signinlog.Row{Refusal: "broker_unreachable"})}, undecided: []signinlog.Undecided{{Program: "cipher", Label: "broker_unreachable", Count: 1}, {Program: "envoy-login", Label: "budget", Count: 1}}},
		"the judge could not read the ends":  {cipher: lines{cipher(service)}, judge: lines{judge(service, unread("ends"), func(l *signinlog.Line) { l.Lasts = 60 })}, want: []signinlog.Row{undecided(listener)}, undecided: []signinlog.Undecided{{Program: "envoy-login", Label: "let in, unread: ends", Count: 1}}},
		"neither could read the ends":        {cipher: lines{cipher(service, unread("ends"))}, judge: lines{judge(service, unread("ends"))}, want: []signinlog.Row{same(listener, 1)}},
		"neither could read the hold":        {cipher: lines{cipher(service, unread("hold"))}, judge: lines{judge(service, unread("hold"))}, want: []signinlog.Row{undecided(listener)}, undecided: []signinlog.Undecided{{Program: "cipher", Label: "let in, unread: hold", Count: 1}, {Program: "envoy-login", Label: "let in, unread: hold", Count: 1}}},
		"neither could read ends and hold":   {cipher: lines{cipher(service, unread("ends hold"))}, judge: lines{judge(service, unread("ends hold"))}, want: []signinlog.Row{undecided(listener)}, undecided: []signinlog.Undecided{{Program: "cipher", Label: "let in, unread: ends hold", Count: 1}, {Program: "envoy-login", Label: "let in, unread: ends hold", Count: 1}}},
		"neither could read the labels":      {cipher: lines{cipher(service, noRights)}, judge: lines{judge(service, noRights)}, want: []signinlog.Row{undecided(listener)}, undecided: []signinlog.Undecided{{Program: "cipher", Label: "let in, unread: labels", Count: 1}, {Program: "envoy-login", Label: "let in, unread: labels", Count: 1}}},
		"only Cipher has a line":             {cipher: lines{cipher(service)}, want: []signinlog.Row{{Name: "listener/a", User: "service", NoJudge: 1}}},
		"only the judge has a line":          {judge: lines{judge(service)}, want: []signinlog.Row{{Name: "listener/a", User: "service", NoCipher: 1}}},
		"one connection at two sets of hubs": {cipher: lines{cipher(service, func(l *signinlog.Line) { l.Hub = "native" })}, judge: lines{judge(service)}, want: []signinlog.Row{{Name: "listener/a", User: "service", NoCipher: 1}, {Hub: "native", Name: "listener/a", User: "service", NoJudge: 1}}},

		"Cipher decides twice alike":               {cipher: lines{cipher(service), cipher(service, func(l *signinlog.Line) { l.Level = 2 })}, judge: lines{judge(service)}, want: []signinlog.Row{same(listener, 1)}},
		"Cipher decides twice, once undecided":     {cipher: lines{cipher(service, refused("budget", true)), cipher(service)}, judge: lines{judge(service)}, want: []signinlog.Row{same(listener, 1)}},
		"Cipher refuses, then reads no ends":       {cipher: lines{cipher(service, refused("service_ended", false)), cipher(service, unread("ends"))}, judge: lines{judge(service, refused("service_ended", false))}, want: []signinlog.Row{undecided(listener)}, undecided: []signinlog.Undecided{{Program: "cipher", Label: "let in, unread: ends", Count: 1}}},
		"Cipher decides twice and not alike":       {cipher: lines{cipher(service), cipher(service, func(l *signinlog.Line) { l.Rights = "r2" })}, judge: lines{judge(service)}, want: []signinlog.Row{different(listener, 0)}, fields: []string{"cipher cipher: rights"}},
		"the judge decides twice and not alike":    {cipher: lines{cipher(service)}, judge: lines{judge(service), judge(service, func(l *signinlog.Line) { l.Rights = "r2" })}, want: []signinlog.Row{different(listener, 0)}, fields: []string{"envoy-login envoy-login: rights"}},
		"only Cipher has lines, and not one alike": {cipher: lines{cipher(service), cipher(service, func(l *signinlog.Line) { l.Rights = "r2" })}, want: []signinlog.Row{{Name: "listener/a", User: "service", NoJudge: 1}}, fields: []string{"cipher cipher: rights"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := compare(t, overTenMinutes(signinlog.Cipher, row.cipher...), overTenMinutes(signinlog.Judge, row.judge...))
			require.Equal(t, row.want, got.Rows, got.Text())
			require.Equal(t, row.fields, fieldsOf(got), got.Text())
			require.Equal(t, row.undecided, got.Undecided, got.Text())
		})
	}
}

func TestADifferenceShowsItsFirstSignInsAndBothReleases(t *testing.T) {
	t.Parallel()
	var cipher, judge []signinlog.Line
	for i := range int64(5) {
		connection := fmt.Sprintf("U%d", i)
		cipher = append(cipher, service(signinlog.Cipher, connection, minute+i))
		judge = append(judge, service(signinlog.Judge, connection, minute+i, func(l *signinlog.Line) { l.Release, l.Rights = "legion@2", "r2" }))
	}
	got := compare(t, overTenMinutes(signinlog.Cipher, cipher...), overTenMinutes(signinlog.Judge, judge...))
	require.Equal(t, []signinlog.Difference{{
		Fields: "rights", Programs: [2]string{"cipher", "envoy-login"}, Releases: [2]string{"legion@1", "legion@2"}, Count: 5,
		First: [][2]signinlog.Line{{cipher[0], judge[0]}, {cipher[1], judge[1]}, {cipher[2], judge[2]}},
	}}, got.Differences)
	text := got.Text()
	require.Contains(t, text, "different: rights: 5 between cipher legion@1 and envoy-login legion@2\n")
	require.Equal(t, 3, strings.Count(text, `"rights":"r2"`), text)
}

func TestAJudgeThatNeverSeesALinkIsFound(t *testing.T) {
	t.Parallel()
	unseen := func(l *signinlog.Line) { l.Link = "" }
	cipher := overTenMinutes(signinlog.Cipher, session(signinlog.Cipher, "UONE", 2*minute), session(signinlog.Cipher, "UTWO", 3*minute))
	judge := overTenMinutes(signinlog.Judge, session(signinlog.Judge, "UONE", 2*minute, unseen), session(signinlog.Judge, "UTWO", 3*minute, unseen))
	for _, order := range []string{"oldest first", "newest first"} {
		t.Run(order, func(t *testing.T) {
			got := compare(t, cipher, judge)
			require.Equal(t, []signinlog.Row{{Name: "session/native", Same: 1, Different: 1}}, got.Rows)
			require.Equal(t, []string{"cipher envoy-login: link"}, fieldsOf(got))
			require.Equal(t, "UTWO", got.Differences[0].First[0][0].Connection)
			require.Equal(t, signinlog.ExitDifferent, got.Code())
		})
		slices.Reverse(cipher.Lines)
		slices.Reverse(judge.Lines)
	}
}

func TestTwoFirstSignInsAtOnceAreNoDifference(t *testing.T) {
	t.Parallel()
	unseen := func(l *signinlog.Line) { l.Link, l.List = "", "" }
	got := compare(t,
		overTenMinutes(signinlog.Cipher, session(signinlog.Cipher, "UTWO", 2*minute+800), session(signinlog.Cipher, "UONE", 2*minute)),
		overTenMinutes(signinlog.Judge, session(signinlog.Judge, "UONE", 2*minute+10, unseen), session(signinlog.Judge, "UTWO", 2*minute+790, unseen)))
	require.Equal(t, []signinlog.Row{{Name: "session/native", Same: 2}}, got.Rows)
	require.Empty(t, got.Differences)
}

func TestSessionsThatWereNeverComparedAreNamed(t *testing.T) {
	t.Parallel()
	var cipher, judge []signinlog.Line
	for i := range int64(400) {
		connection := fmt.Sprintf("U%d", i)
		cipher = append(cipher, session(signinlog.Cipher, connection, minute+i*second))
		judge = append(judge, session(signinlog.Judge, connection, minute+i*second))
	}
	for i := range int64(5) {
		named := func(l *signinlog.Line) {
			l.Name, l.Link = fmt.Sprintf("session/ses_%d", i), fmt.Sprintf("envoy-path:new-%d", i)
		}
		cipher = append(cipher, session(signinlog.Cipher, fmt.Sprintf("UNEW%d", i), 8*minute-i*second, named))
		if i == 4 {
			judge = append(judge, session(signinlog.Judge, "UNEW4", 8*minute-i*second, named, func(l *signinlog.Line) { l.Link = "" }))
		}
	}
	got := compare(t, overTenMinutes(signinlog.Cipher, cipher...), overTenMinutes(signinlog.Judge, judge...))
	text := got.Text()
	require.Equal(t, signinlog.ExitSame, got.Code(), text)
	require.Contains(t, text, "never compared with a yes of both: 4, the first session/ses_3, session/ses_2, session/ses_1\n")
	require.Contains(t, text, "excused: 1 sign-ins ")
}

func TestEachExitCode(t *testing.T) {
	t.Parallel()
	both := func(count int, changes ...change) (cipher, judge []signinlog.Line) {
		for i := range count {
			connection, at := fmt.Sprintf("U%d", i), minute+int64(i)*second
			cipher = append(cipher, service(signinlog.Cipher, connection, at))
			judge = append(judge, service(signinlog.Judge, connection, at, changes...))
		}
		return cipher, judge
	}
	cipher, judge := both(100)
	_, otherRights := both(1, func(l *signinlog.Line) { l.Rights = "r2" })
	_, unsure := both(100, refused("budget", true))
	onLegacy := func(program string) signinlog.Line {
		return session(program, "ULEGACY", 2*minute, func(l *signinlog.Line) { l.Path = "" })
	}
	calledNative := func(program string) signinlog.Line {
		return session(program, "UCALLED", 2*minute, func(l *signinlog.Line) { l.Name, l.User, l.Path = "session/native", "", "" })
	}
	newLinkAt := func(program, link string) signinlog.Line {
		return session(program, "UNEW", 2*minute, func(l *signinlog.Line) { l.Link = link })
	}
	named := signinlog.Who{Name: "listener/a", User: "service"}
	withoutLine := func(count int64, at int64) []signinlog.WithoutLine {
		return []signinlog.WithoutLine{{At: time.UnixMilli(start + at), LetIn: count, Refused: 50}}
	}
	for name, row := range map[string]struct {
		cipher, judge []signinlog.Line
		withoutLine   []signinlog.WithoutLine
		expected      []signinlog.Who
		want          int
		notCompared   []signinlog.Who
		holes         int64
	}{
		"each was compared":             {cipher: cipher, judge: judge, expected: []signinlog.Who{named}, want: signinlog.ExitSame},
		"one of a hundred is missing":   {cipher: cipher, judge: judge[1:], want: signinlog.ExitSame, holes: 1},
		"two of a hundred are missing":  {cipher: cipher, judge: judge[2:], want: signinlog.ExitTooLittle, holes: 2},
		"two are missing at Cipher":     {cipher: cipher[2:], judge: judge, want: signinlog.ExitTooLittle, holes: 2},
		"two are undecided":             {cipher: cipher, judge: slices.Concat(unsure[:2], judge[2:]), want: signinlog.ExitTooLittle, holes: 2},
		"two have no line":              {cipher: cipher, judge: judge, withoutLine: withoutLine(2, 5*minute), want: signinlog.ExitTooLittle, holes: 2},
		"two had no line before":        {cipher: cipher, judge: judge, withoutLine: withoutLine(2, second), want: signinlog.ExitSame},
		"the judge missed nine of ten":  {cipher: cipher[:10], judge: judge[:1], want: signinlog.ExitTooLittle, holes: 9},
		"a name was only undecided":     {cipher: cipher, judge: unsure, want: signinlog.ExitTooLittle, notCompared: []signinlog.Who{named}, holes: 100},
		"another name never signed in":  {cipher: cipher, judge: judge, expected: []signinlog.Who{{Name: "catchup/b", User: "catchup-store"}}, want: signinlog.ExitTooLittle, notCompared: []signinlog.Who{{Name: "catchup/b", User: "catchup-store"}}},
		"a path had no session":         {cipher: append(slices.Clone(cipher), onLegacy(signinlog.Cipher)), judge: append(slices.Clone(judge), onLegacy(signinlog.Judge)), expected: []signinlog.Who{signinlog.SessionOn("legacy"), signinlog.SessionOn("native")}, want: signinlog.ExitTooLittle, notCompared: []signinlog.Who{signinlog.SessionOn("native")}},
		"a path's link was excused":     {cipher: append(slices.Clone(cipher), newLinkAt(signinlog.Cipher, "envoy-path:1")), judge: append(slices.Clone(judge), newLinkAt(signinlog.Judge, "")), want: signinlog.ExitTooLittle, notCompared: []signinlog.Who{signinlog.SessionOn("native")}},
		"a session has a path's name":   {cipher: append(slices.Clone(cipher), calledNative(signinlog.Cipher)), judge: append(slices.Clone(judge), calledNative(signinlog.Judge)), expected: []signinlog.Who{signinlog.SessionOn("native")}, want: signinlog.ExitTooLittle, notCompared: []signinlog.Who{signinlog.SessionOn("native")}},
		"one session is named":          {cipher: append(slices.Clone(cipher), onLegacy(signinlog.Cipher)), judge: append(slices.Clone(judge), onLegacy(signinlog.Judge)), expected: []signinlog.Who{{Name: "session/ses_a", User: "service"}}, want: signinlog.ExitSame},
		"a difference, and too little":  {cipher: cipher, judge: otherRights, want: signinlog.ExitDifferent, holes: 99},
		"an unread and a decided yes":   {cipher: cipher[:1], judge: []signinlog.Line{service(signinlog.Judge, "U0", minute, func(l *signinlog.Line) { l.Unread = "labels" })}, want: signinlog.ExitTooLittle, notCompared: []signinlog.Who{named}, holes: 1},
		"a name that is unlike somehow": {cipher: cipher[:1], judge: otherRights, expected: []signinlog.Who{named}, want: signinlog.ExitDifferent},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			judge := overTenMinutes(signinlog.Judge, row.judge...)
			judge.WithoutLine = row.withoutLine
			got := compare(t, overTenMinutes(signinlog.Cipher, row.cipher...), judge, row.expected...)
			require.Equal(t, row.want, got.Code(), got.Text())
			require.Equal(t, row.notCompared, got.NotCompared)
			require.Equal(t, row.holes, got.Holes)
		})
	}
	later := overTenMinutes(signinlog.Judge)
	for i := range later.Lines {
		later.Lines[i].At += 60 * minute
	}
	for name, judge := range map[string]signinlog.Log{
		"two different hours": later,
		"no line of a judge":  {},
		"less than a minute":  {Lines: []signinlog.Line{service(signinlog.Judge, "UONE", 0), service(signinlog.Judge, "UTWO", minute-1)}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := signinlog.Compare(overTenMinutes(signinlog.Cipher), judge, nil, margin)
			require.ErrorContains(t, err, "no time that both logs cover")
		})
	}
}

func TestAMarginOfNothingComparesTheWholeRun(t *testing.T) {
	t.Parallel()
	cipher := signinlog.Log{Lines: []signinlog.Line{service(signinlog.Cipher, "UONE", 0), service(signinlog.Cipher, "UTWO", second)}}
	judge := signinlog.Log{Lines: []signinlog.Line{service(signinlog.Judge, "UONE", 7), service(signinlog.Judge, "UTWO", second+7)}}
	got, err := signinlog.Compare(cipher, judge, nil, 0)
	require.NoError(t, err)
	require.Equal(t, []signinlog.Row{{Name: "listener/a", User: "service", Same: 2}}, got.Rows)
	require.Equal(t, signinlog.ExitSame, got.Code())
}

func TestTheComparisonSaysHowLongTheAnswersTook(t *testing.T) {
	t.Parallel()
	took := func(program string, millis ...int64) signinlog.Log {
		var lines []signinlog.Line
		for i, each := range millis {
			lines = append(lines, service(program, fmt.Sprintf("U%d", i), minute+int64(i), func(l *signinlog.Line) { l.Took = each }))
		}
		return overTenMinutes(program, lines...)
	}
	got := compare(t, took(signinlog.Cipher, 90, 3, 4), took(signinlog.Judge, 2, 700, 6))
	require.Equal(t, [2]signinlog.Program{
		{Name: "cipher", Lines: 3, MedianTook: 4, LongestTook: 90},
		{Name: "envoy-login", Lines: 3, MedianTook: 6, LongestTook: 700},
	}, got.Programs)
}

func TestBothFormsOfALogRead(t *testing.T) {
	t.Parallel()
	written := func(at int64, members map[string]any) map[string]any {
		members["time"] = time.UnixMilli(start + at).UTC().Format(time.RFC3339Nano)
		return members
	}
	logOf := func(program string, lines ...signinlog.Line) []map[string]any {
		entries := []map[string]any{
			written(2*minute, map[string]any{"message": signinlog.MessageWithoutLine, "program": program, "let_in": 3, "refused": 4}),
			written(3*minute, map[string]any{"message": "natscallout: answering", "program": program, "hub": []string{"another form"}}),
			written(4*minute, map[string]any{"message": signinlog.Message, signinlog.Member: service("another", "UOTHER", 4*minute)}),
		}
		for _, line := range overTenMinutes(program, lines...).Lines {
			entries = append(entries, written(line.At-start+900, map[string]any{"message": signinlog.Message, signinlog.Member: line}))
		}
		return entries
	}
	marshalled := func(t *testing.T, value any) string {
		t.Helper()
		text, err := json.Marshal(value)
		require.NoError(t, err)
		return string(text)
	}
	aPodWrites := func(t *testing.T, entries []map[string]any) string {
		t.Helper()
		var text strings.Builder
		for _, entry := range entries {
			text.WriteString(marshalled(t, entry) + "\n")
		}
		return text.String()
	}
	gcloudWrites := func(t *testing.T, entries []map[string]any) string {
		t.Helper()
		var array []map[string]any
		for _, entry := range slices.Backward(entries) {
			payload := map[string]any{}
			for member, value := range entry {
				if member != "time" {
					payload[member] = value
				}
			}
			array = append(array, map[string]any{"insertId": "x", "timestamp": entry["time"], "severity": "INFO", "jsonPayload": payload})
		}
		array = append(array, map[string]any{"insertId": "y", "timestamp": written(0, map[string]any{})["time"], "textPayload": "another line"})
		text := marshalled(t, array)
		for _, number := range []string{`"lasts_s":600`, `"let_in":3`, `"level":1`} {
			require.Contains(t, text, number)
			text = strings.ReplaceAll(text, number, number+".0")
		}
		return strings.ReplaceAll(text, fmt.Sprintf(`"at_ms":%d`, start), `"at_ms":1.798848E12`)
	}
	read := func(t *testing.T, form func(*testing.T, []map[string]any) string, program string, lines ...signinlog.Line) signinlog.Log {
		t.Helper()
		log, err := signinlog.ReadLog(strings.NewReader(form(t, logOf(program, lines...))), program)
		require.NoError(t, err)
		return log
	}
	compared := func(t *testing.T, form func(*testing.T, []map[string]any) string, others int) signinlog.Comparison {
		t.Helper()
		cipher := read(t, form, signinlog.Cipher, session(signinlog.Cipher, "UONE", 2*minute), session(signinlog.Cipher, "UTWO", 4*minute))
		judge := read(t, form, signinlog.Judge, session(signinlog.Judge, "UONE", 2*minute), session(signinlog.Judge, "UTWO", 4*minute, func(l *signinlog.Line) { l.Link = "" }))
		require.Equal(t, others, cipher.PassedOver)
		got := compare(t, cipher, judge)
		for i := range got.Programs {
			got.Programs[i].PassedOver = 0
		}
		return got
	}
	got := compared(t, aPodWrites, 2)
	require.Equal(t, []signinlog.Row{{Name: "session/native", Same: 1, Different: 1}}, got.Rows)
	require.Equal(t, signinlog.Program{Name: "cipher", Lines: 2, LetIn: 3, Refused: 4, MedianTook: 5, LongestTook: 5}, got.Programs[0])
	require.Equal(t, got, compared(t, gcloudWrites, 3))

	for name, text := range map[string]string{
		"cut off":                `{"message":"natscallout: decided a sign-in","sign_in":{"at_ms":1`,
		"an array cut off":       `[{"jsonPayload":{"message":"another"}},`,
		"no JSON":                "panic: another line\n",
		"a sign-in with no line": `{"message":"natscallout: decided a sign-in"}`,
		"another form of a line": `[{"jsonPayload":{"message":"natscallout: decided a sign-in","sign_in":{"at_ms":"now"}}}]`,
		"a count with no time":   `{"message":"natscallout: sign-ins without a line","program":"cipher","let_in":1,"refused":0}`,

		"a count with no program":        `{"time":"2027-01-02T00:05:00Z","message":"natscallout: sign-ins without a line","let_in":1,"refused":0}`,
		"a count under another name":     `{"time":"2027-01-02T00:05:00Z","message":"natscallout: sign-ins without a line","program":"cipher","letin":1,"refused":0}`,
		"a count of null":                `{"time":"2027-01-02T00:05:00Z","message":"natscallout: sign-ins without a line","program":"cipher","let_in":1,"refused":null}`,
		"a count below nothing":          `{"time":"2027-01-02T00:05:00Z","message":"natscallout: sign-ins without a line","program":"cipher","let_in":-1,"refused":0}`,
		"a sign-in with no connection":   `{"message":"natscallout: decided a sign-in","sign_in":{"at_ms":1,"program":"cipher","answer":"yes"}}`,
		"a sign-in that has no decision": `{"message":"natscallout: decided a sign-in","sign_in":{"at_ms":1,"program":"cipher","connection":"UONE"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := signinlog.ReadLog(strings.NewReader(text), signinlog.Cipher)
			require.Error(t, err)
		})
	}
}
