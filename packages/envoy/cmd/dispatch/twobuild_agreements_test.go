//go:build twobuild

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/agreements"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/testwait"
)

const agreementWriteBound = 3 * time.Second

type agreer struct{ login, token, tokenID, session string }

func (a agreer) String() string {
	if a.token == "" {
		return a.login
	}
	return "the agent of " + a.login
}

func (a agreer) write(p *dispatchProcess, method, path string, body, into any) error {
	encoded, err := json.Marshal(body)
	if err != nil {
		return err
	}
	header := asUser(a.login)
	if a.token != "" {
		header, path = http.Header{"Authorization": {"Bearer " + a.token}}, path+"?session="+a.session
	}
	began := time.Now()
	answer, err := p.trySend(method, path, string(encoded), header)
	took := time.Since(began)
	if err != nil {
		return fmt.Errorf("%s: %s %s: %w", a, method, path, err)
	}
	if answer.status != http.StatusOK {
		return fmt.Errorf("%s: %s %s answered %s, want 200", a, method, path, answer)
	}
	if took > agreementWriteBound {
		return fmt.Errorf("%s: %s %s took %s, want at most %s", a, method, path, took, agreementWriteBound)
	}
	if err := json.Unmarshal(answer.body, into); err != nil {
		return fmt.Errorf("%s: %s %s answered %s: %w", a, method, path, answer, err)
	}
	return nil
}

type agreementKey struct{ login, thing, words string }

func (k agreementKey) String() string {
	if k.words == "" {
		return k.login + " with " + k.thing
	}
	return fmt.Sprintf("%s with %s in the words %.12s", k.login, k.thing, k.words)
}

type agreementRow struct {
	version          int
	tokenID, session string
	at               time.Time
}

func (r agreementRow) own() bool { return r.tokenID == "" && r.session == "" }

func (r agreementRow) same(other agreementRow) bool {
	return r.version == other.version && r.tokenID == other.tokenID && r.session == other.session && r.at.Equal(other.at)
}

func (r agreementRow) String() string {
	maker := "themselves"
	if !r.own() {
		maker = fmt.Sprintf("the token %q in the session %q", r.tokenID, r.session)
	}
	return fmt.Sprintf("by %s at %s, version %d", maker, r.at.UTC().Format(time.RFC3339Nano), r.version)
}

type agreementLog map[agreementKey]agreementRow

func (l agreementLog) agree(key agreementKey, made agreementRow) {
	if held, stands := l[key]; stands {
		if held.own() {
			return
		}
		made.version = held.version
		if !made.own() {
			made.at = held.at
		}
	}
	l[key] = made
}

func (l agreementLog) takeBack(by agreer, thing string) {
	maps.DeleteFunc(l, func(key agreementKey, held agreementRow) bool {
		return key.login == by.login && key.thing == thing && (by.token == "" || !held.own())
	})
}

func (l agreementLog) kept(thing, words string) (newest agreementKey, agreed bool) {
	for key, row := range l {
		if key.thing != thing {
			continue
		}
		present, before := key.words == words, newest.words == words
		if !agreed || present && !before || present == before && row.at.After(l[newest].at) {
			newest, agreed = key, true
		}
	}
	return newest, agreed
}

func (l agreementLog) apart(stored agreementLog) string {
	var apart []string
	for key, want := range l {
		if got, stands := stored[key]; !stands {
			apart = append(apart, fmt.Sprintf("%s is lost, want it %s", key, want))
		} else if !got.same(want) {
			apart = append(apart, fmt.Sprintf("%s stands %s, want it %s", key, got, want))
		}
	}
	for key, got := range stored {
		if _, made := l[key]; !made {
			apart = append(apart, fmt.Sprintf("%s stands %s, and nobody made it or it was taken back", key, got))
		}
	}
	slices.Sort(apart)
	return strings.Join(apart, "\n")
}

type answeredAsk struct {
	id    string
	event int64
}

func (a answeredAsk) thing() string { return fmt.Sprintf("the answer %d of %s", a.event, a.id) }

const storedAgreementRows = `select login, coalesce('the answer ' || answer_event_id || ' of ' || ask_id::text, 'the decision ' || block_id || ' of ' || artifact_id::text),
	coalesce(text_sha256, ''), coalesce(changed_version, 0), coalesce(token_id, ''), coalesce(session, ''), agreed_at from agreements`

const olderAgreementRows = `
	select login, 'the answer ' || answer_event_id || ' of ' || ask_id::text, '', 0, coalesce(token_id, ''), coalesce(session, ''), agreed_at from answer_agreements
	union all
	select k.kept_by, 'the decision ' || k.block_id || ' of ' || k.artifact_id::text, k.text_sha256, k.changed_version,
		coalesce(link.who -> 'act' ->> 'token_id', ''), coalesce(link.who -> 'act' ->> 'session', ''), k.kept_at
	from decision_keeps k join artifacts a on a.id = k.artifact_id
	left join graph_tuples link on link.from_kind = 'block' and link.from_id = a.ref_key || '#' || k.block_id
		and link.kind = 'kept_by' and link.to_id = k.kept_by and link.at = k.kept_at and link.asserted`

func readAgreements(t *testing.T, database *store.Store, statement string) agreementLog {
	t.Helper()
	rows, err := database.Pool.Query(testwait.Context(t), statement)
	if err != nil {
		t.Fatalf("read the stored agreements: %v", err)
	}
	stored := agreementLog{}
	var key agreementKey
	var row agreementRow
	if _, err := pgx.ForEachRow(rows, []any{&key.login, &key.thing, &key.words, &row.version, &row.tokenID, &row.session, &row.at}, func() error {
		stored[key] = row
		return nil
	}); err != nil {
		t.Fatalf("read the stored agreements: %v", err)
	}
	return stored
}

func requireAgreementRows(t *testing.T, database *store.Store, when string, want agreementLog) {
	t.Helper()
	if apart := want.apart(readAgreements(t, database, storedAgreementRows)); apart != "" {
		t.Errorf("%s, the rows of agreements are not the %d that the writes gave:\n%s", when, len(want), apart)
	}
}

func requireOlderBuildWithoutAgreements(t *testing.T, b *twoBuilds) {
	t.Helper()
	if hasTable(t, b.database, "agreements") {
		t.Skipf("the %s makes the table agreements itself, so it cannot cross the migration that makes it", b.previousName())
	}
}

type agreedEntry struct {
	keepsEntry
	KeptBy *string `json:"kept_by"`
}

type agreementScene struct {
	b               *twoBuilds
	issue, document string
	blocks, people  []string
	sums            map[string]string
	log             agreementLog
}

func newAgreementScene(t *testing.T, b *twoBuilds, p *dispatchProcess, blocks ...string) *agreementScene {
	t.Helper()
	project := uniqueProjectKey(t, "AGR")
	p.createProject(t, project, "Agreements that two builds store")
	issue, _ := p.createIssueIn(t, project, "What people agree with", "A spec.\n")
	var text strings.Builder
	for _, block := range blocks {
		fmt.Fprintf(&text, ":::decision{#%s}\nThe lane of %s is alpha.\n:::\n\n", block, block)
	}
	s := &agreementScene{b: b, issue: issue, blocks: blocks, sums: map[string]string{}, log: agreementLog{}}
	s.document = keepsUpload(t, p, issue, "choices.md", text.String())
	waitForSettlementOwed(t, b.database, s.document, false)
	s.awaitWords(t, "alpha", blocks, p)
	return s
}

func (s *agreementScene) person(login string) agreer {
	if !slices.Contains(s.people, login) {
		s.people = append(s.people, login)
	}
	return agreer{login: login}
}

func (s *agreementScene) agentOf(t *testing.T, p *dispatchProcess, login string) agreer {
	t.Helper()
	agent := s.person(login)
	agent.token, agent.session = p.personalToken(t, login, "person", "approve"), "ses_two_builds_agent_of_"+login
	agent.tokenID = migrateRead[string](t, s.b.database, `select id::text from agent_tokens where owner = $1`, login)
	return agent
}

func (s *agreementScene) entries(t *testing.T, p *dispatchProcess) map[string]agreedEntry {
	t.Helper()
	var read struct {
		Entries []agreedEntry `json:"entries"`
	}
	getJSON(t, p, "/api/v1/issues/"+s.issue+"/decisions", &read)
	byBlock := map[string]agreedEntry{}
	for _, entry := range read.Entries {
		if entry.Document != nil && entry.Document.ArtifactID == s.document {
			byBlock[entry.Document.BlockID] = entry
		}
	}
	return byBlock
}

func (s *agreementScene) awaitWords(t *testing.T, words string, blocks []string, processes ...*dispatchProcess) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("each server to list %d decisions with the word %q", len(blocks), words), func() (string, bool) {
		for _, p := range processes {
			entries := s.entries(t, p)
			for _, block := range blocks {
				entry, listed := entries[block]
				if !listed || !strings.Contains(entry.Text, words) {
					return fmt.Sprintf("the %s lists %s: %t, with the text %q", s.b.buildName(p), block, listed, entry.Text), false
				}
				s.sums[block] = entry.TextSHA256
			}
		}
		return "every decision is listed", true
	})
}

func (s *agreementScene) reword(t *testing.T, block, from, to string, processes ...*dispatchProcess) {
	t.Helper()
	sentence := "The lane of " + block + " is "
	seedAgentCall(t, processes[0], http.MethodPost, "/api/v1/artifacts/"+s.document+"/edits", map[string]any{
		"actor": seedSession(keepsSession),
		"ops":   []map[string]string{{"op": "replace", "find": sentence + from + ".", "with": sentence + to + "."}},
	}, http.StatusOK)
	s.awaitWords(t, to, []string{block}, processes...)
}

func (s *agreementScene) question(t *testing.T, p *dispatchProcess, question string) answeredAsk {
	t.Helper()
	id := seededID(t, "the question "+question, seedAgentCall(t, p, http.MethodPost, "/api/v1/issues/"+s.issue+"/asks", map[string]any{
		"question": question, "options": []map[string]string{{"label": "Ship"}, {"label": "Wait"}}, "actor": seedSession("ses_two_builds_asker"),
	}, http.StatusCreated))
	p.call(t, http.MethodPost, "/api/v1/asks/"+id+"/answer", `{"selected":["Ship"],"expected_edited_at":null}`, http.StatusOK)
	return answeredAsk{id, migrateRead[int64](t, s.b.database, `select id from events where type = 'ask.answered' and payload ->> 'id' = $1`, id)}
}

func (s *agreementScene) decision(block string) string {
	return "the decision " + block + " of " + s.document
}

func (s *agreementScene) keyOf(by agreer, block string) agreementKey {
	return agreementKey{by.login, s.decision(block), s.sums[block]}
}

type agreementRoute int

const (
	postKeep agreementRoute = iota
	putState
)

func (s *agreementScene) keep(p *dispatchProcess, by agreer, block string, route agreementRoute) (agreementRow, error) {
	method, path := http.MethodPost, "/api/v1/artifacts/"+s.document+"/blocks/"+block+"/keep"
	body := map[string]string{"text_sha256": s.sums[block]}
	if route == putState {
		method, path = http.MethodPut, "/api/v2/issues/"+s.issue+"/decisions/"+block+"/state"
		body["state"] = "kept"
	}
	var kept struct {
		ChangedVersion int       `json:"changed_version"`
		KeptBy         string    `json:"kept_by"`
		KeptAt         time.Time `json:"kept_at"`
	}
	if err := by.write(p, method, path, body, &kept); err != nil {
		return agreementRow{}, err
	}
	if kept.KeptBy != by.login || kept.KeptAt.IsZero() {
		return agreementRow{}, fmt.Errorf("the agreement of %s with %s is answered as that of %q at %s", by, block, kept.KeptBy, kept.KeptAt)
	}
	return agreementRow{kept.ChangedVersion, by.tokenID, by.session, kept.KeptAt}, nil
}

func markAnswer(p *dispatchProcess, log agreementLog, by agreer, ask answeredAsk, agreed bool) error {
	var mark struct {
		Agreed   bool       `json:"agreed"`
		AgreedAt *time.Time `json:"agreed_at"`
	}
	if err := by.write(p, http.MethodPut, "/api/v1/asks/"+ask.id+"/agreement", map[string]any{"answer_event_id": ask.event, "agreed": agreed}, &mark); err != nil {
		return err
	}
	key := agreementKey{login: by.login, thing: ask.thing()}
	if !agreed {
		log.takeBack(by, key.thing)
	} else if mark.AgreedAt == nil {
		return fmt.Errorf("the agreement of %s with %s is answered without its time", by, key.thing)
	} else {
		log.agree(key, agreementRow{tokenID: by.tokenID, session: by.session, at: *mark.AgreedAt})
	}
	if _, stands := log[key]; stands != mark.Agreed {
		return fmt.Errorf("%s asks for agreed %t with %s and is answered agreed %t, want %t", by, agreed, key.thing, mark.Agreed, stands)
	}
	return nil
}

func (s *agreementScene) agree(t *testing.T, p *dispatchProcess, by agreer, block string, route agreementRoute) {
	t.Helper()
	made, err := s.keep(p, by, block, route)
	if err != nil {
		t.Fatalf("on the %s: %v", s.b.buildName(p), err)
	}
	s.log.agree(s.keyOf(by, block), made)
}

func (s *agreementScene) mark(t *testing.T, p *dispatchProcess, by agreer, ask answeredAsk, agreed bool) {
	t.Helper()
	if err := markAnswer(p, s.log, by, ask, agreed); err != nil {
		t.Fatalf("on the %s: %v", s.b.buildName(p), err)
	}
}

func (s *agreementScene) takeBack(t *testing.T, login, block string) {
	t.Helper()
	ctx := testwait.Context(t)
	if err := pgx.BeginFunc(ctx, s.b.database.Pool, func(tx pgx.Tx) error {
		if err := store.LockOwner(ctx, tx, store.IssueOwner(s.issue)); err != nil {
			return err
		}
		removed, _, err := agreements.TakeBack(ctx, tx, login, agreements.Decision{ArtifactID: s.document, BlockID: block, TextSHA256: s.sums[block]}, agreements.Maker{})
		if err == nil && len(removed) == 0 {
			return errors.New("nothing was removed")
		}
		return err
	}); err != nil {
		t.Fatalf("take back the agreement of %s with %s: %v", login, block, err)
	}
	s.log.takeBack(agreer{login: login}, s.decision(block))
}

func (s *agreementScene) listed(t *testing.T, p *dispatchProcess, login string) agreementLog {
	t.Helper()
	answer := p.send(t, http.MethodGet, "/api/v1/me/agreements?limit=200", "", asUser(login))
	var list struct {
		Rows []struct {
			AskID         string    `json:"ask_id"`
			AnswerEventID int64     `json:"answer_event_id"`
			AgreedAt      time.Time `json:"agreed_at"`
			ThroughToken  *struct {
				Session   string `json:"session"`
				TokenName string `json:"token_name"`
			} `json:"through_token"`
		} `json:"rows"`
	}
	if answer.status != http.StatusOK || json.Unmarshal(answer.body, &list) != nil {
		t.Fatalf("the %s lists the agreements of %s: %s", s.b.buildName(p), login, answer)
	}
	listed := agreementLog{}
	for _, row := range list.Rows {
		made := agreementRow{at: row.AgreedAt}
		if through := row.ThroughToken; through != nil {
			made.session = through.Session
			if through.TokenName != "" {
				made.tokenID = "named"
			}
		}
		listed[agreementKey{login: login, thing: answeredAsk{row.AskID, row.AnswerEventID}.thing()}] = made
	}
	return listed
}

func (s *agreementScene) requireShown(t *testing.T, when string, processes ...*dispatchProcess) {
	t.Helper()
	requireAgreementRows(t, s.b.database, when, s.log)
	for _, p := range processes {
		entries := s.entries(t, p)
		for _, block := range s.blocks {
			entry, want := entries[block], "nobody, waiting true"
			if kept, agreed := s.log.kept(s.decision(block), entry.TextSHA256); agreed {
				want = fmt.Sprintf("%s with the words %s, waiting %t", kept.login, kept.words, kept.words != entry.TextSHA256)
			}
			got := fmt.Sprintf("nobody, waiting %t", entry.WaitingReview)
			if entry.KeptBy != nil {
				got = fmt.Sprintf("%s with the words %s, waiting %t", *entry.KeptBy, orNone(entry.KeptTextSum), entry.WaitingReview)
			}
			if got != want {
				t.Errorf("%s, the %s shows %s, whose words are %s, as agreed with by %s; want %s", when, s.b.buildName(p), block, entry.TextSHA256, got, want)
			}
		}
		for _, login := range s.people {
			want := agreementLog{}
			for key, row := range s.log {
				if key.login == login && key.words == "" {
					if row.tokenID != "" {
						row.tokenID = "named"
					}
					want[key] = row
				}
			}
			if apart := want.apart(s.listed(t, p, login)); apart != "" {
				t.Errorf("%s, the %s does not list the %d answers that %s agrees with:\n%s", when, s.b.buildName(p), len(want), login, apart)
			}
		}
	}
}

type agreementLoad struct {
	writes  atomic.Int64
	refused int
	first   error
	longest time.Duration
	end     func()
}

func startAgreementLoad(t *testing.T, write func(n int) error) *agreementLoad {
	t.Helper()
	load := &agreementLoad{}
	stopped, done := make(chan struct{}), make(chan struct{})
	load.end = sync.OnceFunc(func() { close(stopped); <-done })
	go func() {
		defer close(done)
		for n := 0; ; n++ {
			select {
			case <-stopped:
				return
			default:
			}
			began := time.Now()
			err := write(n)
			load.longest = max(load.longest, time.Since(began))
			if err != nil {
				load.refused++
				if load.first == nil {
					load.first = err
				}
			}
			load.writes.Add(1)
		}
	}()
	t.Cleanup(load.end)
	return load
}

func (l *agreementLoad) awaitMore(t *testing.T, when string) {
	t.Helper()
	before := l.writes.Load()
	testwait.Eventually(t, "the client to agree four times more "+when, func() bool { return l.writes.Load() >= before+4 })
}

func (l *agreementLoad) finish(t *testing.T, who string) {
	t.Helper()
	l.end()
	count := l.writes.Load()
	t.Logf("%s: %d writes, %d refused, the longest took %s", who, count, l.refused, l.longest)
	if count == 0 || l.refused > 0 {
		t.Errorf("%s: %d of %d writes were refused or took too long, want at least one write and none of these; the first: %v", who, l.refused, count, l.first)
	}
}

func TestThePreviousReleaseAgreesAcrossTheMigration(t *testing.T) {
	t.Parallel()
	agreeAcrossTheMigration(t, openReleaseBeforeBuild(t))
}

func TestTheRollbackFloorAgreesAcrossTheMigration(t *testing.T) {
	t.Parallel()
	agreeAcrossTheMigration(t, openRollbackFloorBuild(t))
}

func agreeAcrossTheMigration(t *testing.T, build previousBuild) {
	t.Helper()
	const decisions, questions, people = 100, 3, 34
	b := unmigratedPair(t, build)
	dispatchSlots.reserve(t, 1)
	older := b.startPrevious(t, nil)
	requireOlderBuildWithoutAgreements(t, b)

	blocks := []string{"together", "handed", "busy"}
	for n := range decisions {
		blocks = append(blocks, fmt.Sprintf("d%d", n))
	}
	s := newAgreementScene(t, b, older, blocks...)
	crowd := make([]agreer, people)
	for n := range crowd {
		if login := fmt.Sprintf("person%d", n); n%6 == 0 {
			crowd[n] = s.agentOf(t, older, login)
		} else {
			crowd[n] = s.person(login)
		}
	}
	asks := make([]answeredAsk, questions)
	for n := range asks {
		asks[n] = s.question(t, older, fmt.Sprintf("Does lane %d ship?", n))
		for _, one := range crowd {
			s.mark(t, older, one, asks[n], true)
		}
	}
	for n := range decisions {
		s.agree(t, older, crowd[n%people], fmt.Sprintf("d%d", n), postKeep)
	}
	ada, bela, cleo := s.person("ada"), s.person("bela"), s.person("cleo")
	agentOfCleo := s.agentOf(t, older, "cleo")
	first, err := s.keep(older, ada, "together", postKeep)
	if err == nil {
		_, err = s.keep(older, cleo, "handed", postKeep)
	}
	if err != nil {
		t.Fatalf("on the %s: %v", b.previousName(), err)
	}
	s.agree(t, older, bela, "together", postKeep)
	s.agree(t, older, agentOfCleo, "handed", postKeep)
	if apart := s.log.apart(readAgreements(t, b.database, olderAgreementRows)); apart != "" {
		t.Fatalf("before the migration, the old places of the %s do not hold the %d agreements that stand:\n%s", b.previousName(), len(s.log), apart)
	}
	lost := 2
	if links := migrateRead[int](t, b.database, `select count(*) from (
		select distinct on (to_id) asserted from graph_tuples
		where from_kind = 'block' and from_id = (select ref_key from artifacts where id = $1::uuid) || '#together' and kind = 'kept_by' and to_kind = 'person'
		order by to_id, seq desc) link where asserted`, s.document); links == 2 {
		lost = 1
		s.log.agree(s.keyOf(ada, "together"), first)
	}

	busy := s.question(t, older, "Does the busy lane ship?")
	var writers []agreer
	for _, login := range []string{"wren", "xeno", "yara"} {
		writers = append(writers, s.person(login), s.agentOf(t, older, login))
	}
	keeper := s.person("zora")
	marks := agreementLog{}
	var kept agreementRow
	var keptAt []time.Time
	load := startAgreementLoad(t, func(n int) error {
		if n%2 == 0 {
			n /= 2
			return markAnswer(older, marks, writers[n%len(writers)], busy, n%5 != 4)
		}
		made, err := s.keep(older, keeper, "busy", postKeep)
		if err == nil {
			kept, keptAt = made, append(keptAt, made.at)
		}
		return err
	})
	load.awaitMore(t, "before the migration")
	page := lanePage(t)
	step := startLaneMigrate(t, b.executable, b.databaseURL(t), page, nil)
	requireLaneMigrate(t, b.database, page, step)
	load.awaitMore(t, "after the migration")
	load.finish(t, "the client of the "+b.previousName()+" during the migration")

	maps.Copy(s.log, marks)
	kept.at = readAgreements(t, b.database, storedAgreementRows)[s.keyOf(keeper, "busy")].at
	if !slices.ContainsFunc(keptAt, kept.at.Equal) {
		t.Errorf("the agreement of %s with the busy decision stands at %s, which none of its %d writes was answered", keeper, kept.at, len(keptAt))
	}
	s.log[s.keyOf(keeper, "busy")] = kept
	if warning := fmt.Sprintf(`agreements with a decision that an older build lost before: %d"`, lost); !strings.Contains(step.Output.String(), warning) {
		t.Errorf("the migration does not warn %s:\n%s", warning, step.Output)
	}
	s.requireShown(t, "after the migration", older)

	s.agree(t, older, ada, "together", postKeep)
	s.agree(t, older, bela, "together", postKeep)
	s.agree(t, older, agentOfCleo, "together", postKeep)
	s.mark(t, older, crowd[1], asks[0], false)
	s.requireShown(t, "after new writes over the connections from before the migration", older)
	stop(t, older)
	older = b.startPrevious(t, nil)
	s.requireShown(t, "after a restart on the new schema", older)
}

func TestThePreviousReleaseAgreesBesideThisBuild(t *testing.T) {
	t.Parallel()
	agreeBesideEachOther(t, openReleaseBeforeBuild(t))
}

func TestTheRollbackFloorAgreesBesideThisBuild(t *testing.T) {
	t.Parallel()
	agreeBesideEachOther(t, openRollbackFloorBuild(t))
}

func agreeBesideEachOther(t *testing.T, build previousBuild) {
	t.Helper()
	b := newTwoBuildsOf(t, build)
	dispatchSlots.reserve(t, 2)
	older, newer := b.startPrevious(t, nil), b.startCurrent(t, nil)
	s := newAgreementScene(t, b, older, "again", "lastolder", "lastnewer", "agent", "pair")
	s.awaitWords(t, "alpha", s.blocks, older, newer)
	ada, bela := s.person("ada"), s.person("bela")
	agentOfCleo := s.agentOf(t, older, "cleo")
	cleo := s.person("cleo")
	agree := func(p *dispatchProcess, by agreer, block string, route agreementRoute) {
		t.Helper()
		s.agree(t, p, by, block, route)
		s.requireShown(t, fmt.Sprintf("after %s agreed with %s on the %s", by, block, b.buildName(p)), older, newer)
	}
	mark := func(p *dispatchProcess, by agreer, ask answeredAsk, agreed bool) {
		t.Helper()
		s.mark(t, p, by, ask, agreed)
		s.requireShown(t, fmt.Sprintf("after %s set agreed %t with an answer on the %s", by, agreed, b.buildName(p)), older, newer)
	}

	ofOlder, ofNewer := s.question(t, older, "Does the first lane ship?"), s.question(t, newer, "Does the second lane ship?")
	mark(older, ada, ofOlder, true)
	mark(newer, bela, ofOlder, true)
	mark(newer, agentOfCleo, ofNewer, true)
	mark(older, cleo, ofNewer, true)
	mark(newer, ada, ofOlder, false)
	mark(older, bela, ofOlder, false)
	mark(older, agentOfCleo, ofNewer, false)

	agree(older, ada, "again", postKeep)
	agree(older, bela, "again", putState)
	agree(older, ada, "again", postKeep)
	for _, last := range []*dispatchProcess{older, newer} {
		block := "lastolder"
		if last == newer {
			block = "lastnewer"
		}
		agree(newer, ada, block, putState)
		s.reword(t, block, "alpha", "beta", older, newer)
		agree(older, ada, block, postKeep)
		s.reword(t, block, "beta", "alpha", older, newer)
		agree(last, ada, block, postKeep)
	}
	agree(older, agentOfCleo, "agent", postKeep)
	agree(newer, cleo, "agent", postKeep)

	agree(older, ada, "pair", postKeep)
	agree(newer, bela, "pair", postKeep)
	for _, login := range []string{"bela", "ada"} {
		s.takeBack(t, login, "pair")
		s.requireShown(t, "after "+login+" took back the agreement with pair", older, newer)
	}

	elsewhere := uniqueProjectKey(t, "AGM")
	older.createProject(t, elsewhere, "Where the document goes")
	migrateSQL(t, b.database, `update artifacts set project_key = $1 where id = $2`, elsewhere, s.document)
	s.requireShown(t, "after the document moved to another project", older, newer)
	agree(older, ada, "pair", postKeep)
	agree(older, bela, "pair", postKeep)
	agree(newer, cleo, "pair", postKeep)
	for _, login := range []string{"cleo", "bela", "ada"} {
		s.takeBack(t, login, "pair")
		s.requireShown(t, "after "+login+" took back the agreement with pair in the other project", older, newer)
	}

	stop(t, older, newer)
	older = b.startPrevious(t, nil)
	s.requireShown(t, "with the older build alone", older)
	s.agree(t, older, bela, "pair", postKeep)
	s.mark(t, older, bela, ofNewer, true)
	s.requireShown(t, "after new writes of the older build alone", older)
	newer = b.startCurrent(t, nil)
	s.requireShown(t, "after the return of this build", older, newer)
}

func TestThePreviousReleaseAndThisOneAgreeOverHTTPAtOnce(t *testing.T) {
	t.Parallel()
	agreeOverHTTPAtOnce(t, openReleaseBeforeBuild(t))
}

func TestTheRollbackFloorAndThisReleaseAgreeOverHTTPAtOnce(t *testing.T) {
	t.Parallel()
	agreeOverHTTPAtOnce(t, openRollbackFloorBuild(t))
}

func watchDeadlocks(t *testing.T, database *store.Store) func(what string) {
	t.Helper()
	const deadlocks = `select deadlocks from pg_stat_database where datname = current_database()`
	own := append(migrateRead[[]string](t, database, `select coalesce(array_agg(distinct application_name), '{}') from pg_stat_activity
		where datname = current_database() and backend_type = 'client backend'`), database.Pool.Config().ConnConfig.RuntimeParams["application_name"])
	before := migrateRead[int64](t, database, deadlocks)
	return func(what string) {
		t.Helper()
		testwait.Until(t, "the connections of both servers to end, which then have reported their deadlocks", func() (string, bool) {
			left := migrateRead[string](t, database, `select coalesce(string_agg(application_name || ' ' || pid, ', '), '') from pg_stat_activity
				where datname = current_database() and backend_type = 'client backend' and application_name <> all($1::text[])`, own)
			return left, left == ""
		})
		if now := migrateRead[int64](t, database, deadlocks); now != before {
			t.Errorf("%s ended in %d deadlocks, want none", what, now-before)
		}
	}
}

const decisionsApartFromTheirAgreements = `
	select coalesce(string_agg(format('%s: the old row is %s, and the newest agreement with its words is %s',
		thing.block_id, coalesce(k::text, 'missing'), coalesce(newest::text, 'missing')), e'\n'), '')
	from (select artifact_id, block_id from decision_keeps union select artifact_id, block_id from agreements where artifact_id is not null) thing
	left join decision_keeps k on k.artifact_id = thing.artifact_id and k.block_id = thing.block_id
	left join lateral (
		select g.text_sha256, g.changed_version, g.login, g.agreed_at from agreements g
		where g.artifact_id = thing.artifact_id and g.block_id = thing.block_id
		order by (g.text_sha256 is not distinct from k.text_sha256) desc, g.agreed_at desc, g.id desc limit 1) newest on true
	where (k.text_sha256, k.changed_version, k.kept_by, k.kept_at) is distinct from (newest.text_sha256, newest.changed_version, newest.login, newest.agreed_at)`

func agreeOverHTTPAtOnce(t *testing.T, build previousBuild) {
	t.Helper()
	const clients = 8
	b := newTwoBuildsOf(t, build)
	dispatchSlots.reserve(t, 2)
	requireNoDeadlocks := watchDeadlocks(t, b.database)
	older := b.startPrevious(t, map[string]string{"PGAPPNAME": "twobuild agreements older"})
	newer := b.startCurrent(t, map[string]string{"PGAPPNAME": "twobuild agreements newer"})
	servers := []*dispatchProcess{older, newer}
	s := newAgreementScene(t, b, older, "d0", "d1", "d2", "d3")
	s.awaitWords(t, "alpha", s.blocks, servers...)
	asks := make([]answeredAsk, len(s.blocks))
	for n := range asks {
		asks[n] = s.question(t, servers[n%2], fmt.Sprintf("Does lane %d ship?", n))
	}
	for n, server := range servers {
		early := s.person(fmt.Sprintf("early%d", n))
		s.agree(t, server, early, s.blocks[n], postKeep)
		s.mark(t, server, early, asks[n], true)
	}

	seed := rand.Uint64()
	t.Logf("the seed of the writes is %d", seed)
	logs, makers := make([]agreementLog, clients), make([][]agreer, clients)
	for n := range clients {
		login := fmt.Sprintf("client%d", n)
		logs[n], makers[n] = agreementLog{}, []agreer{s.person(login), s.agentOf(t, servers[n%2], login)}
	}
	loads := make([]*agreementLoad, clients)
	for n := range clients {
		random, log := rand.New(rand.NewPCG(seed, uint64(n))), logs[n]
		loads[n] = startAgreementLoad(t, func(int) error {
			server, by, thing := servers[random.IntN(2)], makers[n][random.IntN(2)], random.IntN(len(asks))
			if random.IntN(2) == 0 {
				return markAnswer(server, log, by, asks[thing], random.IntN(3) > 0)
			}
			route := postKeep
			if server == newer && by.token == "" {
				route = agreementRoute(random.IntN(2))
			}
			made, err := s.keep(server, by, s.blocks[thing], route)
			if err == nil {
				log.agree(s.keyOf(by, s.blocks[thing]), made)
			}
			return err
		})
	}
	testwait.Span(t, 5*time.Second, "the span is the load: eight clients agree on both builds for that long")
	for n, load := range loads {
		load.finish(t, fmt.Sprintf("client %d of both builds", n))
		maps.Copy(s.log, logs[n])
	}

	s.requireShown(t, "after the writes of both builds at once", servers...)
	if apart := migrateRead[string](t, b.database, decisionsApartFromTheirAgreements); apart != "" {
		t.Errorf("after the writes of both builds at once, decisions stand apart from their agreements:\n%s", apart)
	}
	stop(t, servers...)
	requireNoDeadlocks("the writes of both builds at once")
}

func TestAnEndedKeyFillOfThePreviousReleaseStaysEnded(t *testing.T) {
	t.Parallel()
	b := unmigratedPair(t, openReleaseBeforeBuild(t))
	dispatchSlots.reserve(t, 1)
	quick := map[string]string{"DISPATCH_TEST_LEASE_INTERVAL": "2s"}
	older := b.startPrevious(t, quick)
	requireOlderBuildWithoutAgreements(t, b)
	ask := answeredAsk{}
	facts.LoadHandWrittenRows(t, b.database.Pool)
	if err := b.database.Pool.QueryRow(testwait.Context(t), `
		with file as (
			insert into artifacts (session_id, slug, name, kind, created_by)
			values ($1, 'cover-png', 'cover.png', 'image', jsonb_build_object('kind', 'session', 'id', $1::text))
			returning id
		), ask as (
			insert into asks (artifact_id, author, question, state, answer)
			select id, jsonb_build_object('kind', 'session', 'id', $1::text), 'Which photo goes on the cover?', 'answered',
				jsonb_build_object('user', $2::text, 'text', 'The second one.', 'at', to_char(now() at time zone 'utc', 'YYYY-MM-DD"T"HH24:MI:SS"Z"'))
			from file returning *
		), answered as (
			insert into events (artifact_id, seq, type, actor, payload, notify)
			select artifact_id, 1, 'ask.answered', jsonb_build_object('kind', 'user', 'id', $2::text), to_jsonb(ask), false from ask
			returning id
		)
		select ask.id::text, answered.id from ask, answered`, "ses_two_builds_without_a_project", dispatchTestLogin).Scan(&ask.id, &ask.event); err != nil {
		t.Fatalf("store an answered question without a project: %v", err)
	}
	facts.DropHandWrittenRows(t, b.database.Pool)
	log := agreementLog{}
	if err := markAnswer(older, log, agreer{login: "ada"}, ask, true); err != nil {
		t.Fatalf("on the %s: %v", b.previousName(), err)
	}

	testwait.Eventually(t, "the "+b.previousName()+" to name the steps of its key fill", func() bool {
		return migrateRead[bool](t, b.database, `select count(*) = 2 from key_fills where table_name in ('asks', 'answer_agreements')`)
	})
	migrateSQL(t, b.database, `update key_fills set started_at = now() where table_name = 'asks'`)
	refused := startLaneMigrate(t, b.executable, b.databaseURL(t), lanePage(t), nil)
	finishLaneMigrate(t, refused, 1)
	if !strings.Contains(refused.Output.String(), "run migrate again") {
		t.Errorf("migrate beside a started key fill does not say what to do:\n%s", refused.Output)
	}
	if kind := migrateRead[string](t, b.database, `select relkind::text from pg_class where oid = 'answer_agreements'::regclass`); kind != "r" || hasTable(t, b.database, "agreements") {
		t.Fatalf("migrate beside a started key fill leaves answer_agreements as relkind %q and agreements there %t, want the table alone", kind, hasTable(t, b.database, "agreements"))
	}

	const openSteps = `select coalesce(string_agg(table_name, ', ' order by table_name), '') from key_fills where done_at is null`
	migrateSQL(t, b.database, `update key_fill_control set duty = 1, wal_bytes_per_second = $1, paused = false`, int64(1)<<40)
	testwait.Until(t, "the key fill of the "+b.previousName()+" to end every step", func() (string, bool) {
		open := migrateRead[string](t, b.database, openSteps)
		return migrateRead[string](t, b.database, `select 'paused ' || paused || ', stopped because "' || coalesce(stopped_because, '') || '"' from key_fill_control`) + ", open: " + open, open == ""
	})
	b.migrateLane(t, b.executable)
	requireAgreementStepsEnded := func(when string) {
		t.Helper()
		if open := migrateRead[string](t, b.database, openSteps+` and table_name in ('artifact_versions', 'artifacts', 'asks', 'answer_agreements', 'agreements', 'decision_keeps')`); open != "" {
			t.Errorf("%s, steps of the key fill that write agreements are open: %s", when, open)
		}
	}
	requireAgreementStepsEnded("after the migration")
	requireAgreementRows(t, b.database, "after the migration behind an ended key fill", log)
	if owner := migrateRead[string](t, b.database, `select coalesce(owner, 'nobody') from agreements`); owner != "person:ada" {
		t.Errorf("the agreement with an answer without a project belongs to %s, want person:ada", owner)
	}

	stop(t, older)
	older = b.startPrevious(t, quick)
	older.awaitLoggedLine(t, logLine("dispatch duty: leased pass ran", "lease", "key-fill"))
	requireAgreementStepsEnded("after a pass of the " + b.previousName() + " on the new schema")
	if stopped := migrateRead[string](t, b.database, `select coalesce(stopped_because, '') from key_fill_control`); stopped != "" {
		t.Errorf("the key fill of the %s stopped itself on the new schema: %s", b.previousName(), stopped)
	}
}
