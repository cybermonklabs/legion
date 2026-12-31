package accountgate

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natslayout"
)

const (
	senders = "listener webhook-listener edge-listener dispatch-listener dispatch"
	hour    = 60
)

var kindsNow = time.Date(2027, 1, 20, 12, 0, 0, 0, time.UTC)

func minutes(n int) time.Duration { return time.Duration(n) * time.Minute }

var relativeForm = regexp.MustCompile(`[+-]\d+m`)

// settingOf reads a setting in which a time is a number of minutes from now, as dispatch@+60m.
func settingOf(t testing.TB, text string) setting {
	t.Helper()
	text, native := strings.CutPrefix(text, "native ")
	text, shared := strings.CutPrefix(text, "shared ")
	kinds, err := natslayout.ParseKinds(relativeForm.ReplaceAllStringFunc(text, func(relative string) string {
		after, err := time.ParseDuration(relative)
		require.NoError(t, err)
		return kindsNow.Add(after).Format(time.RFC3339)
	}))
	require.NoError(t, err)
	return setting{kinds: kinds, native: native, shared: shared}
}

type kindsScene struct {
	*testing.T
	question
}

// newKindsScene is a hub of three servers that all answer and hold long lists of ended connections, whose
// file fits, and a login program a that asks for next. Each program of running has a copy that has run for
// a day and whose setting was let go.
func newKindsScene(t *testing.T, next string, running map[string]string) *kindsScene {
	t.Helper()
	s := &kindsScene{t, question{program: "a", asked: settingOf(t, next), rollout: minutes(10), fits: true, pace: livePace, records: records{logins: map[string]login{}}}}
	s.look.reconnects = livePace.reconnects
	for i := range 3 {
		s.look.Servers = append(s.look.Servers, ServerLook{Name: fmt.Sprintf("hub-%d", i), Now: kindsNow, EndedSince: kindsNow.Add(-24 * time.Hour)})
	}
	for _, program := range slices.Sorted(maps.Keys(running)) {
		s.runs(program, running[program])
		s.let(program, running[program])
	}
	return s
}

func (s *kindsScene) copyOf(program, text string, started, ended int) {
	shown := settingOf(s, text)
	c := LoginCopy{Program: program, Kinds: shown.kinds.String(), Native: shown.native, Started: kindsNow.Add(minutes(started))}
	if ended != 0 {
		c.Ended = kindsNow.Add(minutes(ended))
	}
	s.look.Servers[len(program)%3].Copies = append(s.look.Servers[len(program)%3].Copies, c)
}

func (s *kindsScene) runs(program, text string) { s.copyOf(program, text, -24*hour, 0) }

func (s *kindsScene) endedAgo(program, text string, ago time.Duration) {
	s.copyOf(program, text, -24*hour, -1)
	copies := s.look.Servers[len(program)%3].Copies
	copies[len(copies)-1].Ended = kindsNow.Add(-ago)
}

func (s *kindsScene) stopAll() {
	for i := range s.look.Servers {
		s.look.Servers[i].Copies = nil
	}
}

func (s *kindsScene) let(program string, texts ...string) {
	held := login{rollout: minutes(10)}
	for _, text := range texts {
		held.let = append(held.let, settingOf(s, text))
	}
	held.shown = &held.let[0]
	s.records.logins[program] = held
}

func (s *kindsScene) client(kind, account string) {
	s.look.Servers[1].Clients = append(s.look.Servers[1].Clients, ClientCount{Kind: kind, Account: account, Count: 1})
}

func (s *kindsScene) silence() {
	name := s.look.Servers[2].Name
	s.look.Servers[2] = ServerLook{Name: name, Silent: true}
}

func (s *kindsScene) shorten() { s.look.Servers[0].EndedSince = kindsNow.Add(-minutes(5)) }

func (s *kindsScene) requireAnswer(refusal string) {
	s.Helper()
	given := s.answer()
	if refusal == "" {
		require.Empty(s, given.refusals)
		return
	}
	require.Contains(s, strings.Join(given.refusals, "\n"), refusal)
}

// An update takes at most one step in each of the two orders, forward or back, whatever the other order
// does and whatever a kind outside both does.
func TestAccountGateKindsTakeOneStepOfEachOrder(t *testing.T) {
	t.Parallel()
	type step struct {
		words string
		place int
	}
	first := []step{{"", 0}, {"session", 1}, {"session dispatch", 2}, {"session " + senders, 2}}
	second := []step{{"", 0}, {"jsread", 1}, {"jsread topology", 2}}
	free := []step{{"", 0}, {"daemon", 0}}
	near := func(a, b step) bool { return a.place-b.place <= 1 && b.place-a.place <= 1 }
	for _, a1 := range first {
		for _, a2 := range second {
			for _, a3 := range free {
				from := strings.TrimSpace(a1.words + " " + a2.words + " " + a3.words)
				for _, b1 := range first {
					for _, b2 := range second {
						for _, b3 := range free {
							next := strings.TrimSpace(b1.words + " " + b2.words + " " + b3.words)
							s := newKindsScene(t, next, map[string]string{"a": from})
							s.pace.logins = 0
							given := s.answer()
							require.Equal(t, near(a1, b1) && near(a2, b2), len(given.refusals) == 0, "from %q to %q: %s", from, next, given.refusals)
						}
					}
				}
			}
		}
	}
}

// Before a kind moves, the ones before it are through: with no client left, at every program, long enough,
// and by a list that can tell.
func TestAccountGateKindsWaitUntilTheKindsBeforeAreThrough(t *testing.T) {
	t.Parallel()
	const all = "session " + senders
	requireRows(t, map[string]kindsRow{
		"forward, a client of the kind before":     {"session", "session dispatch", func(s *kindsScene) { s.client("session", "$G") }, "session is still in $G: 1 of session in $G on hub-1"},
		"forward, a client in its new account":     {"session", "session dispatch", func(s *kindsScene) { s.client("session", "AGENT") }, ""},
		"forward, a client that nobody knows":      {"session", "session dispatch", func(s *kindsScene) { s.client(ClientUnknown, "$G") }, "1 of unknown in $G on hub-1"},
		"forward, a daemon in $G":                  {"session", "session dispatch", func(s *kindsScene) { s.client("daemon", "$G"); s.client(ClientDaemonUser, "$G") }, ""},
		"forward, a silent server":                 {"session", "session dispatch", func(s *kindsScene) { s.silence() }, "hub-2 did not answer"},
		"forward, a file that does not fit":        {"session", "session dispatch", func(s *kindsScene) { s.fits = false }, "Deploy the hub first"},
		"a free kind, a file that does not fit":    {"", "daemon", func(s *kindsScene) { s.fits = false }, "Deploy the hub first"},
		"the first step, a file that does not fit": {"", "session", func(s *kindsScene) { s.fits = false }, "Deploy the hub first"},
		"a free kind, a silent server":             {"", "daemon", func(s *kindsScene) { s.silence() }, "hub-2 did not answer"},
		"back, a file that does not fit":           {"session dispatch", "session", func(s *kindsScene) { s.fits = false }, ""},

		"19 minutes after the last old copy":      {"session", "session dispatch", func(s *kindsScene) { s.copyOf("a", "", -600, -19) }, "until 2027-01-20T12:01:00Z"},
		"20 minutes after the last old copy":      {"session", "session dispatch", func(s *kindsScene) { s.copyOf("a", "", -600, -20) }, ""},
		"19 minutes after one of another program": {"session", "session dispatch", func(s *kindsScene) { s.copyOf("b", "", -600, -19) }, "until 2027-01-20T12:01:00Z"},
		"soon after a copy that had it":           {"session", "session dispatch", func(s *kindsScene) { s.copyOf("a", "session", -600, -1) }, ""},
		"a step in the other order":               {"session jsread", "session dispatch jsread", func(s *kindsScene) { s.copyOf("a", "session", -600, -1) }, ""},
		"soon after one nobody can read": {"session", "session dispatch", func(s *kindsScene) {
			s.copyOf("a", "session", -600, -1)
			s.look.Servers[1].Copies[len(s.look.Servers[1].Copies)-1].Kinds = "later-kind"
		}, "a login of session from before can last until 2027-01-20T12:19:00Z"},

		"a short list and no look before": {"session", "session dispatch", func(s *kindsScene) { s.shorten() }, "hub-0 cannot tell"},
		"a short list and a look 19 minutes ago": {"session", "session dispatch", func(s *kindsScene) {
			s.shorten()
			s.records.left = map[string]time.Time{leftKey("session", false): kindsNow.Add(-minutes(19))}
		}, "at 2027-01-20T12:01:00Z"},
		"a short list and a look 20 minutes ago": {"session", "session dispatch", func(s *kindsScene) {
			s.shorten()
			s.records.left = map[string]time.Time{leftKey("session", false): kindsNow.Add(-minutes(20))}
		}, ""},

		"a second program without the kind before":   {"session", "session dispatch", func(s *kindsScene) { s.runs("b", ""); s.let("b", "") }, "a running copy of b"},
		"a second program let go without it":         {"session", "session dispatch", func(s *kindsScene) { s.runs("b", "session"); s.let("b", "session", "") }, "in the setting of b"},
		"this program let go without it":             {"session", "session dispatch", func(s *kindsScene) { s.let("a", "session", "") }, "in the setting of a"},
		"a second program that has it":               {"session", "session dispatch", func(s *kindsScene) { s.runs("b", "session"); s.let("b", "session") }, ""},
		"a kind before with a time ahead":            {"jsread@+90m", "jsread@+90m topology@+91m", nil, "jsread has not changed over"},
		"a kind before with a time for its way back": {"jsread@until:+90m", "jsread@until:+90m topology@until:+89m", nil, "topology has not changed over, so it takes no time for the way back"},

		"a shared login that is connected":         {"session", "session dispatch", func(s *kindsScene) { s.client(ClientShared, "$G") }, "shared login is left: 1 of"},
		"a shared login in the hub's file":         {"session", "session listener", func(s *kindsScene) { s.fileShared = 1 }, "the hub's file holds 1"},
		"this program admits one":                  {"session", "shared session listener", nil, "while a admits a shared login"},
		"this program admitted one":                {"shared session", "session listener", nil, "a admits a shared login, or was let go with one"},
		"another program admits one":               {"session", "session listener", func(s *kindsScene) { s.runs("b", "session"); s.let("b", "shared session") }, "b admits a shared login"},
		"another program that never asked":         {"session", "session listener", func(s *kindsScene) { s.runs("b", "session") }, "whether b admits"},
		"a shared login beside a step of topology": {"jsread", "jsread topology", func(s *kindsScene) { s.client(ClientShared, "$G"); s.fileShared = 1 }, ""},
		"a shared login beside the sessions' step": {"", "session", func(s *kindsScene) { s.client(ClientShared, "$G"); s.fileShared = 1 }, ""},

		"topology, a reader in $G":              {"jsread", "jsread topology", func(s *kindsScene) { s.client("jsread", "$G") }, "1 of jsread in $G"},
		"topology, a session in $G":             {"jsread", "jsread topology", func(s *kindsScene) { s.client("session", "$G") }, ""},
		"topology, 19 minutes after the last":   {"jsread", "jsread topology", func(s *kindsScene) { s.copyOf("b", "", -600, -19) }, "a login of jsread"},
		"topology, a second program without it": {"jsread", "jsread topology", func(s *kindsScene) { s.runs("b", ""); s.let("b", "") }, "a running copy of b"},
		"topology, one let go without it":       {"jsread", "jsread topology", func(s *kindsScene) { s.runs("b", "jsread"); s.let("b", "jsread", "") }, "in the setting of b"},

		"the readers back, a store in a new account": {"jsread", "", func(s *kindsScene) { s.look.Servers[1].Stores = []string{"$G", "JETSTREAM"} }, "a store stands in the account JETSTREAM"},
		"the readers back, stores in $G":             {"jsread", "", func(s *kindsScene) { s.look.Servers[1].Stores = []string{"$G"} }, ""},
		"the readers back, topology elsewhere":       {"jsread", "", func(s *kindsScene) { s.runs("b", "jsread topology"); s.let("b", "jsread topology") }, "topology has not gone back in the setting of a running copy of b"},
		"topology back, a store in a new account":    {"jsread topology", "jsread", func(s *kindsScene) { s.look.Servers[1].Stores = []string{"JETSTREAM"} }, ""},
		"topology back, while native is offered":     {"native jsread topology", "native jsread", nil, ""},

		"the sessions back, a sender in its account": {"session", "", func(s *kindsScene) { s.client("dispatch", "DISPATCH") }, "1 of dispatch in DISPATCH"},
		"the sessions back, a sender in $G":          {"session", "", func(s *kindsScene) { s.client("dispatch", "$G") }, ""},
		"the sessions back, a daemon in its account": {"session", "", func(s *kindsScene) { s.client("daemon", "DAEMON") }, ""},
		"the sessions back, one nobody knows":        {"session", "", func(s *kindsScene) { s.client(ClientUnknown, "DISPATCH") }, "1 of unknown in DISPATCH"},
		"the sessions back, a client of $SYS":        {"session", "", func(s *kindsScene) { s.client(ClientUnknown, "$SYS") }, ""},
		"the sessions back, one sender has not":      {"session dispatch", "", nil, "dispatch has not gone back"},
		"the sessions back, 19 minutes after":        {"session", "", func(s *kindsScene) { s.copyOf("a", "session listener", -600, -19) }, "a login of listener"},
		"the sessions back, 20 minutes after":        {"session", "", func(s *kindsScene) { s.copyOf("a", "session listener", -600, -20) }, ""},
		"the sessions back, a short list":            {"session", "", func(s *kindsScene) { s.shorten() }, "hub-0 cannot tell"},
		"the sessions back, a silent server":         {"session", "", func(s *kindsScene) { s.silence() }, "hub-2 did not answer"},

		"the daemons back, the role service":          {"daemon", "", func(s *kindsScene) { s.roleService = true }, "role service"},
		"the daemons back, while native is offered":   {"native " + all + " daemon", "native " + all, nil, ""},
		"the daemons forward beside the role service": {"", "daemon", func(s *kindsScene) { s.roleService = true }, ""},
	})
}

type kindsRow struct {
	from, next string
	change     func(s *kindsScene)
	refusal    string
}

func requireRows(t *testing.T, rows map[string]kindsRow) {
	for name, row := range rows {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newKindsScene(t, row.next, map[string]string{"a": row.from})
			if row.change != nil {
				row.change(s)
			}
			s.requireAnswer(row.refusal)
		})
	}
}

// Before its time, a step can be moved and taken back with no question of the order or the count. A change
// that lets the kind move sooner, or at once, keeps its questions.
func TestAccountGateKindsMoveATimeOrTakeItBack(t *testing.T) {
	t.Parallel()
	const (
		there = "session dispatch@+60m"
		until = "session dispatch@until:+60m"
	)
	unready := func(s *kindsScene) { s.client("session", "$G"); s.copyOf("a", "", -600, -1) }
	unfit := func(s *kindsScene) { unready(s); s.fits = false }
	silent := func(s *kindsScene) { unready(s); s.silence() }
	requireRows(t, map[string]kindsRow{
		"no change":                        {there, there, unready, ""},
		"later":                            {there, "session dispatch@+90m", unready, ""},
		"earlier":                          {there, "session dispatch@+30m", unready, ""},
		"taken away":                       {there, "session", unready, ""},
		"back, later":                      {until, "session dispatch@until:+90m", unready, ""},
		"back, earlier":                    {until, "session dispatch@until:+30m", unready, ""},
		"back, taken away":                 {until, "session dispatch", unready, ""},
		"and two steps of the other order": {there + " jsread topology", "session dispatch@+90m", unready, "topology has not gone back"},

		"no change, a file that does not fit":        {there, there, unfit, ""},
		"later, a file that does not fit":            {there, "session dispatch@+90m", unfit, ""},
		"taken away, a file that does not fit":       {there, "session", unfit, ""},
		"earlier, a file that does not fit":          {there, "session dispatch@+30m", unfit, "Deploy the hub first"},
		"back, later, a file that does not fit":      {until, "session dispatch@until:+90m", unfit, ""},
		"back, taken away, a file that does not fit": {until, "session dispatch", unfit, ""},
		"back, earlier, a file that does not fit":    {until, "session dispatch@until:+30m", unfit, ""},

		"no change, a silent server":        {there, there, silent, ""},
		"later, a silent server":            {there, "session dispatch@+90m", silent, ""},
		"taken away, a silent server":       {there, "session", silent, ""},
		"earlier, a silent server":          {there, "session dispatch@+30m", silent, "hub-2 did not answer"},
		"back, later, a silent server":      {until, "session dispatch@until:+90m", silent, ""},
		"back, taken away, a silent server": {until, "session dispatch", silent, ""},
		"back, earlier, a silent server":    {until, "session dispatch@until:+30m", silent, "hub-2 did not answer"},

		"at once":                               {there, "session dispatch", unready, "session is still in $G"},
		"at once, with nobody left":             {there, "session dispatch", nil, ""},
		"at once, 19 minutes after":             {there, "session dispatch", func(s *kindsScene) { s.copyOf("a", "", -600, -19) }, "a login of session"},
		"back at once, while native is offered": {"native " + until, "session", nil, "a running copy of a offers native"},
		"back at once":                          {until, "session", unready, ""},

		"a first time, a session in $G":        {"session", there, func(s *kindsScene) { s.client("session", "$G") }, "session is still in $G"},
		"a first time, 19 minutes after":       {"session", there, func(s *kindsScene) { s.copyOf("a", "", -600, -19) }, "a login of session"},
		"a first time, a shared login left":    {"session", there, func(s *kindsScene) { s.fileShared = 1 }, "the hub's file holds 1"},
		"a first time, an unfit file":          {"session", there, func(s *kindsScene) { s.fits = false }, "Deploy the hub first"},
		"a first time":                         {"session", there, nil, ""},
		"a first time back, native is offered": {"native session dispatch", until, nil, "a running copy of a offers native"},
		"a first time back":                    {"session dispatch", until, nil, ""},

		"later, once it has come":                  {"session dispatch@-5m", there, nil, "dispatch has changed over, so it takes no time for the way there"},
		"back, later, once it has come":            {"session dispatch@until:-5m", until, nil, "dispatch has not changed over, so it takes no time for the way back"},
		"a time there for a kind that has moved":   {"session dispatch", there, nil, "dispatch has changed over"},
		"a time back for a kind that has not":      {"session", until, nil, "dispatch has not changed over"},
		"a time there after a time back":           {until, there, nil, "dispatch has changed over"},
		"a time that one copy elsewhere has seen":  {"session", there, func(s *kindsScene) { s.runs("b", "session dispatch"); s.let("b", "session dispatch") }, "dispatch has changed over"},
		"the word alone, once it has come":         {"session dispatch@-5m", "session dispatch", unready, ""},
		"no word, once it has come":                {"native session dispatch@until:-5m", "native session", unready, ""},
		"the word alone, less than a minute after": {"session dispatch@+0m", "session dispatch", unready, "session is still in $G"},
	})
}

// No time comes in the middle of a change: neither before the logins from before have ended, nor, where an
// update changes a time, before each copy can have the new setting.
func TestAccountGateKindsKeepATimeOutOfAChange(t *testing.T) {
	t.Parallel()
	const near, late = "session dispatch@+5m", "session dispatch@+60m"
	beside := func(text string) func(s *kindsScene) {
		return func(s *kindsScene) { s.runs("b", text); s.let("b", text) }
	}
	requireRows(t, map[string]kindsRow{
		"a first time within a rollout and a login":   {"session", "session dispatch@+24m", nil, "It would pass with a time from 2027-01-20T12:25:00Z on"},
		"a first time after both":                     {"session", "session dispatch@+25m", nil, ""},
		"an earlier time within both":                 {late, "session dispatch@+24m", nil, "It would pass with a time from 2027-01-20T12:25:00Z on"},
		"a first time back within both":               {"session dispatch", "session dispatch@until:+24m", nil, "It would pass with a time from 2027-01-20T12:25:00Z on"},
		"a time that comes within the rollout":        {"session dispatch@+10m", "session", nil, "It would have passed before 2027-01-20T12:00:00Z"},
		"a time that comes after the rollout":         {"session dispatch@+11m", "session", nil, ""},
		"moved, when it comes within the rollout":     {"session dispatch@+10m", late, nil, "comes before each copy can have the new setting"},
		"a time back that comes within the rollout":   {"session dispatch@until:+10m", "session dispatch", nil, "comes before each copy can have the new setting"},
		"a time that comes within two rollouts":       {"session dispatch@+20m", "session", beside("session dispatch@+20m"), "comes before each copy can have the new setting"},
		"a time that comes after two rollouts":        {"session dispatch@+21m", "session", beside("session dispatch@+21m"), ""},
		"another time beside it":                      {"session dispatch@+20m", "session", beside("session dispatch@+21m"), ""},
		"a time that was let go elsewhere, no copy":   {"session dispatch@+20m", "session", func(s *kindsScene) { s.runs("b", "session"); s.let("b", "session", "session dispatch@+20m") }, "comes before each copy can have the new setting"},
		"no length of the rollout, a first time":      {"session", late, func(s *kindsScene) { s.rollout = 0 }, "set rolloutSeconds"},
		"no length of the rollout, a time taken away": {late, "session", func(s *kindsScene) { s.rollout = 0 }, "set rolloutSeconds"},
		"no length of the rollout elsewhere":          {late, "session", func(s *kindsScene) { s.runs("b", late) }, "how long a rollout of b can take"},
		"no length of the rollout, no time":           {"session", "session dispatch", func(s *kindsScene) { s.rollout = 0 }, ""},

		"the time that another program shows": {"session", near, beside(near), ""},
		"the later one of two that others show": {"session", "session dispatch@+20m", func(s *kindsScene) {
			beside(near)(s)
			s.runs("c", "session dispatch@+20m")
			s.let("c", "session dispatch@+20m")
		}, "is too near"},
		"the rest of a program that was cut off":     {"session", near, func(s *kindsScene) { s.runs("a", near) }, ""},
		"a time that another let go and no copy has": {"session", near, func(s *kindsScene) { s.runs("b", "session"); s.let("b", "session", near) }, "is too near"},

		"a first time that has come, a session in $G": {"session", "session dispatch@-5m", func(s *kindsScene) { s.client("session", "$G") }, "session is still in $G"},
		"a first time that has come":                  {"session", "session dispatch@-5m", nil, ""},

		"two times, the earlier has come: to the later":   {"session dispatch@-5m", late, beside(late), "dispatch has changed over"},
		"two times, both have come: to the later":         {"session dispatch@-9m", "session dispatch@-5m", beside("session dispatch@-5m"), ""},
		"two times, the earlier has come: to the earlier": {late, "session dispatch@-5m", beside("session dispatch@-5m"), ""},
		"two times, the earlier is near: to the later":    {near, late, beside(late), "comes before each copy can have the new setting"},
		"two times, the earlier is near: to the earlier":  {late, near, beside(near), ""},
		"two times, the earlier is far: to the later":     {"session dispatch@+30m", late, beside(late), ""},

		"the next step, 19 minutes after a time":             {"jsread@-19m", "jsread topology", nil, "a login of jsread from before can last until 2027-01-20T12:01:00Z"},
		"the next step, 20 minutes after a time":             {"jsread@-20m", "jsread topology", nil, ""},
		"the next step, the time taken from its word since":  {"jsread", "jsread topology", func(s *kindsScene) { s.copyOf("a", "jsread@-19m", -600, -10) }, "a login of jsread"},
		"the next step, after a time that brought it back":   {"jsread", "jsread topology", func(s *kindsScene) { s.copyOf("a", "jsread@until:-300m", -600, -19) }, "a login of jsread"},
		"the sessions back, after a time that let one there": {"session", "", func(s *kindsScene) { s.copyOf("a", "session dispatch@-300m", -600, -19) }, "a login of dispatch"},
		"the next step, before the time":                     {"jsread@+90m", "jsread@+90m topology@+100m", nil, "jsread has not changed over"},
	})
}

// Copies that somebody undid get the setting from before again in one go, and a deploy that was cut off
// is judged by what each program was let go with.
func TestAccountGateKindsGiveACopyThatCameBackItsSettingAgain(t *testing.T) {
	t.Parallel()
	const whole = "session " + senders + " jsread topology daemon"
	undone := func(shown string, more func(s *kindsScene)) func(s *kindsScene) {
		return func(s *kindsScene) {
			s.let("a", shown)
			s.client("session", "$G")
			s.client(ClientShared, "$G")
			if more != nil {
				more(s)
			}
		}
	}
	requireRows(t, map[string]kindsRow{
		"over more than one step":                     {"", whole, undone(whole, nil), ""},
		"beside undone copies of another program":     {"", whole, undone(whole, func(s *kindsScene) { s.runs("b", ""); s.let("b", whole) }), ""},
		"right after the last older copy":             {"", whole, undone(whole, func(s *kindsScene) { s.copyOf("a", "", -600, -1) }), ""},
		"to fewer kinds":                              {"native " + whole, "jsread", undone("jsread", nil), ""},
		"a file that does not fit":                    {"", whole, undone(whole, func(s *kindsScene) { s.fits = false }), "Deploy the hub first"},
		"to fewer kinds, a file that does not fit":    {whole, "jsread", undone("jsread", func(s *kindsScene) { s.fits = false }), ""},
		"a silent server":                             {"", whole, undone(whole, func(s *kindsScene) { s.silence() }), "hub-2 did not answer"},
		"and one step more":                           {"", whole + " measure", undone(whole, nil), "session has not changed over"},
		"a time that is far":                          {"", "session dispatch@+600m", undone("session dispatch@+600m", nil), ""},
		"a time that is near":                         {"", "session dispatch@+20m", undone("session dispatch@+20m", nil), "is too near"},
		"a time ahead, and theirs has come":           {"session dispatch@-5m", "session dispatch@+60m", undone("session dispatch@+60m", nil), "dispatch has changed over"},
		"a time that has come, and theirs too":        {"session dispatch@-9m", "session dispatch@-5m", undone("session dispatch@-5m", nil), ""},
		"the word alone, once its time has come":      {"", "session dispatch", undone("session dispatch@-5m", nil), ""},
		"the word alone, while its time is ahead":     {"", "session dispatch", undone("session dispatch@+60m", nil), "session is still in $G"},
		"a time that comes later than theirs":         {"session dispatch@+5m", "session dispatch@+60m", undone("session dispatch@+60m", nil), "comes before each copy can have the new setting"},
		"later than theirs, a file that does not fit": {"session dispatch@+30m", "session dispatch@+60m", undone("session dispatch@+60m", func(s *kindsScene) { s.fits = false }), ""},
		"later than theirs, a silent server":          {"session dispatch@+30m", "session dispatch@+60m", undone("session dispatch@+60m", func(s *kindsScene) { s.silence() }), ""},

		"cut off on the way there, then one more session": {"session", "session dispatch", func(s *kindsScene) { s.let("a", "session", "session dispatch"); s.client("session", "$G") }, "session is still in $G"},
		"cut off half way there, then one more session": {"session", "session dispatch", func(s *kindsScene) {
			s.let("a", "session", "session dispatch")
			s.runs("a", "session dispatch")
			s.client("session", "$G")
		}, "session is still in $G"},
		"a copy of a deploy that was cut off, and then undone":   {"session", "session dispatch", func(s *kindsScene) { s.let("a", "session dispatch", "session"); s.client("session", "$G") }, "session is still in $G"},
		"taken back before a copy had it: the setting of before": {whole, whole, func(s *kindsScene) { s.let("a", whole, "session jsread") }, ""},
		"an offer of native, taken back before a copy had it":    {"session dispatch", "session", func(s *kindsScene) { s.let("a", "session dispatch", "native session dispatch", "session dispatch") }, ""},
		"an offer of native that no copy has yet":                {"session dispatch", "session", func(s *kindsScene) { s.let("a", "session dispatch", "native session dispatch") }, "a, as it was last let go, offers native"},
		"an offer of native in this update":                      {"session dispatch", "native session", nil, "this update of a offers native"},
		"an offer of native that goes in this update":            {"native session dispatch", "session", nil, "Take the offer away first, in an update of its own"},
		"an offer of native in another program":                  {"session dispatch", "session", func(s *kindsScene) { s.runs("b", "native session dispatch"); s.let("b", "native session dispatch") }, "a running copy of b offers native"},
		"an offer of native, at a time":                          {"native session dispatch", "session dispatch@until:+60m", nil, "a running copy of a offers native"},
		"cut off on the way back, a copy that connects again": {"session", "session", func(s *kindsScene) {
			s.let("a", "session dispatch", "session")
			s.endedAgo("a", "session dispatch", 29*time.Second)
			s.newPath = []string{"dispatch"}
		}, "use a store or a service of the new path"},
		"cut off on the way back, a copy that has ended": {"session", "session", func(s *kindsScene) {
			s.let("a", "session dispatch", "session")
			s.endedAgo("a", "session dispatch", 30*time.Second)
			s.newPath = []string{"dispatch"}
		}, ""},
		"a store of the new path":                 {"session dispatch", "session", func(s *kindsScene) { s.newPath = []string{"listener", "dispatch"} }, "use a store or a service of the new path"},
		"a store of the new path of another kind": {"session dispatch", "session", func(s *kindsScene) { s.newPath = []string{"listener"} }, ""},
	})
	for _, kind := range strings.Fields(senders) {
		for _, next := range []string{"native session", "native session " + kind + "@until:+60m"} {
			s := newKindsScene(t, next, map[string]string{"a": "native session " + kind})
			s.requireAnswer(kind + " may not go back while")
			s = newKindsScene(t, strings.TrimPrefix(next, "native "), map[string]string{"a": "session " + kind})
			s.requireAnswer("")
			require.True(t, s.answer().countsSessions, next)
			s.newPath = []string{kind}
			s.requireAnswer(kind + " may not go back while its settings use")
		}
	}
	for next, counts := range map[string]bool{"session dispatch jsread topology": false, "session dispatch jsread daemon": false, "session jsread topology daemon": true} {
		require.Equal(t, counts, newKindsScene(t, next, map[string]string{"a": "session dispatch jsread topology daemon"}).answer().countsSessions, next)
	}
}

// A login program without a copy starts with what the others show, and with the whole setting where none
// runs. A setting that cannot be read is no setting without kinds.
func TestAccountGateKindsLetAFirstDeployStart(t *testing.T) {
	t.Parallel()
	const whole = "session " + senders + " jsread topology daemon"
	first := func(others map[string]string, more func(s *kindsScene)) func(s *kindsScene) {
		return func(s *kindsScene) {
			s.stopAll()
			s.records.logins = map[string]login{}
			for program, text := range others {
				s.runs(program, text)
				s.let(program, text)
			}
			if more != nil {
				more(s)
			}
		}
	}
	requireRows(t, map[string]kindsRow{
		"beside another program":                  {"", "jsread topology", first(map[string]string{"b": "topology jsread"}, nil), ""},
		"beside another program, one kind less":   {"", "jsread", first(map[string]string{"b": "jsread topology"}, nil), "A copy of b shows jsread,topology"},
		"beside another program, one kind more":   {"", "jsread topology daemon", first(map[string]string{"b": "jsread topology"}, nil), "exactly the kinds"},
		"beside two programs that differ":         {"", "jsread", first(map[string]string{"b": "jsread", "c": ""}, nil), "A copy of c shows none"},
		"beside another program, a silent server": {"", "jsread", first(map[string]string{"b": "jsread"}, func(s *kindsScene) { s.silence() }), "hub-2 did not answer"},
		"beside another program, its time":        {"", "daemon@+5m", first(map[string]string{"b": "daemon@+5m"}, nil), ""},
		"alone":                                   {"", whole, first(nil, nil), ""},
		"alone, after a first try": {"", whole, first(nil, func(s *kindsScene) {
			s.let("a", "")
			held := s.records.logins["a"]
			held.shown = nil
			s.records.logins["a"] = held
		}), ""},
		"alone, a shared login in the hub's file": {"", whole, first(nil, func(s *kindsScene) { s.fileShared = 1 }), "the hub's file holds 1"},
		"alone, a file that does not fit":         {"", whole, first(nil, func(s *kindsScene) { s.fits = false }), "Deploy the hub first"},
		"alone, 19 minutes after the last copy":   {"", whole, first(nil, func(s *kindsScene) { s.copyOf("b", "", -600, -19) }), "a login of session"},
		"alone, a session in $G":                  {"", whole, first(nil, func(s *kindsScene) { s.client("session", "$G") }), "session is still in $G"},
		"alone, no kind":                          {"", "", first(nil, func(s *kindsScene) { s.fits = false; s.client("session", "$G") }), ""},
		"alone, a time that is near":              {"", "daemon@+5m", first(nil, nil), "is too near"},
		"no copy for a moment":                    {"session", "session dispatch", func(s *kindsScene) { s.stopAll() }, ""},
		"no copy for a moment, two steps":         {"", "session dispatch", func(s *kindsScene) { s.stopAll() }, ""},
		"no copy for a moment, two steps beside another program": {"", "session dispatch", func(s *kindsScene) {
			s.stopAll()
			s.runs("b", "")
			s.let("b", "")
		}, "session has not changed over in the setting of a running copy of b"},
		"no copy for a moment, one step beside another program": {"session", "session dispatch", func(s *kindsScene) {
			s.stopAll()
			s.runs("b", "session")
			s.let("b", "session")
		}, ""},
		"no copy for a moment, a silent server": {"", "session dispatch", func(s *kindsScene) { s.stopAll(); s.silence() }, "hub-2 did not answer"},
		"alone, a time for the way back":        {"", "daemon@until:+60m", first(nil, nil), "daemon has not changed over, so it takes no time for the way back"},
		"alone, after a try that admitted shared ones": {"", whole, first(nil, func(s *kindsScene) {
			s.let("a", "shared ")
			held := s.records.logins["a"]
			held.shown = nil
			s.records.logins["a"] = held
		}), ""},
	})
	s := newKindsScene(t, "", map[string]string{"a": ""})
	s.look.Servers[1].Copies[0].Kinds = "later-kind"
	s.requireAnswer("cannot read")
}

// A look writes down that every copy has had the setting of the last deploy, also where that ended before the
// look, as far back as each server's list reaches. An older setting that differs in the shared logins alone
// stays until an update of the program went on to its end, since no copy shows the difference.
func TestAccountGateKindsNoteASettingThatEachCopyHad(t *testing.T) {
	t.Parallel()
	const older, newer = "session", "session dispatch"
	undone := func(s *kindsScene) {
		s.copyOf("a", older, -600, -50)
		s.copyOf("a", newer, -51, -10)
		s.copyOf("a", older, -9, 0)
	}
	for name, row := range map[string]struct {
		change  func(s *kindsScene)
		updated string
		shown   string
		let     []string
	}{
		"each copy has it now":             {func(s *kindsScene) { s.copyOf("a", newer, -5, 0) }, "", newer, []string{newer}},
		"one copy has not":                 {func(s *kindsScene) { s.copyOf("a", newer, -5, 0); s.copyOf("a", older, -600, 0) }, "", older, []string{older, newer}},
		"one connects again now":           {func(s *kindsScene) { s.copyOf("a", newer, -5, 0); s.endedAgo("a", older, 10*time.Second) }, "", older, []string{older, newer}},
		"no copy runs":                     {func(*kindsScene) {}, "", older, []string{older, newer}},
		"each had it, and then came back":  {undone, "", newer, []string{newer}},
		"none had it alone":                {func(s *kindsScene) { s.copyOf("a", newer, -51, -10); s.copyOf("a", older, -600, 0) }, "", older, []string{older, newer}},
		"each had it before it was let go": {func(s *kindsScene) { s.copyOf("a", newer, -200, -100); s.copyOf("a", older, -98, 0) }, "", older, []string{older, newer}},
		"a list that does not reach back":  {func(s *kindsScene) { undone(s); s.shorten() }, "", older, []string{older, newer}},
		"a server that does not answer":    {func(s *kindsScene) { s.copyOf("a", newer, -5, 0); s.silence() }, "", older, []string{older, newer}},
		"a shared login, no end of an update": {func(s *kindsScene) {
			s.let("a", "shared "+newer, newer)
			s.copyOf("a", newer, -5, 0)
		}, "", newer, []string{"shared " + newer, newer}},
		"a shared login, the end of an update": {func(s *kindsScene) {
			s.let("a", "shared "+newer, newer)
			s.copyOf("a", newer, -5, 0)
		}, "a", newer, []string{newer}},
		"a shared login, the end of an update beside an older copy": {func(s *kindsScene) {
			s.let("a", "shared "+newer, newer)
			undone(s)
		}, "a", newer, []string{"shared " + newer, newer}},
		"a shared login, the end of an update of another program": {func(s *kindsScene) {
			s.let("a", "shared "+newer, newer)
			s.copyOf("a", newer, -5, 0)
		}, "b", newer, []string{"shared " + newer, newer}},
	} {
		s := newKindsScene(t, "", nil)
		s.let("a", older, newer)
		row.change(s)
		held := s.records.logins["a"]
		held.since = kindsNow.Add(-minutes(60))
		s.records.logins["a"] = held
		noted := s.records.noting(s.look, livePace, row.updated).logins["a"]
		var let []setting
		for _, text := range row.let {
			let = append(let, settingOf(t, text))
		}
		require.Equal(t, let, noted.let, name)
		require.True(t, noted.shown.shownAs(settingOf(t, row.shown)), "%s: %s", name, noted.shown)
	}
}
