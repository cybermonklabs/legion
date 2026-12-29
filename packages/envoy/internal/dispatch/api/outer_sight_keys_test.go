package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var outerSightKeyTable = regexp.MustCompile(`(?i)\brequest_key(s|_steps)\b`)

type outerSightKeySent struct {
	key        string
	answer     *httptest.ResponseRecorder
	statements []requestTraceStatement
}

type outerSightKeyPair struct {
	write   unreadableRowWrite
	row     unreadableRowSeeded
	callers []unreadableRowCaller
	missing bool
}

func TestAnOuterSightRefusalLooksUpClaimsAndKeepsNoRequestKey(t *testing.T) {
	t.Parallel()
	issuer := newServiceTokenIssuer(t)
	rig := newPrivateProjectRig(t, testServerOptions{envoyURL: liveSessionListener(t).URL, oidc: issuer.verifier(t), tracer: requestTracer{}})
	seedMember(t, rig.database, rig.deps, unlistedPerson, "full", "")
	seeds := &unreadableRowSeeds{t: t, rig: rig}
	private := seeds.place(privateTestProject)

	mounted := map[string]apiRoute{}
	for _, route := range rig.served.routes() {
		mounted[route.Method+" "+route.Pattern] = route
	}
	var outer, kept []unreadableRowWrite
	var list strings.Builder
	for _, write := range seeds.routeWrites() {
		held, why := outerSightHolds(t, rig.served, mounted, write)
		kind := "not outer sight"
		if held {
			kind = "outer sight"
			outer = append(outer, write)
			if outerSightKeepsKeys(write) {
				kept = append(kept, write)
			}
		}
		list.WriteString(kind + "\t" + write.route + "\t" + why + "\n")
	}

	personal := mintPersonalToken(t, rig.handler, unlistedPerson, "the unlisted person's token", nil).Token
	const personBroker = "the unlisted person's broker token naming no project"
	brokerAnswer := personScopedTokenAnswer(rig.caller.jkt)
	brokerAnswer.Person, brokerAnswer.Session = unlistedPerson, "unlisted-person-broker-session"
	rig.broker.Says(personBroker, brokerAnswer)
	bearer := func(token string) func(*testing.T, string, string, any) *http.Request {
		return func(t *testing.T, method, path string, body any) *http.Request {
			return brokerRequest(t, method, path, body, "Bearer "+token, "")
		}
	}
	browser := unreadableRowCaller{name: "the unlisted person at a browser", request: func(t *testing.T, method, path string, body any) *http.Request {
		return withPerson(brokerRequest(t, method, path, body, "", ""), unlistedPerson)
	}}
	personalToken := unreadableRowCaller{name: "the unlisted person's personal token", namesSession: true, request: bearer(personal)}
	persons := []unreadableRowCaller{browser, personalToken, {name: personBroker, request: func(t *testing.T, method, path string, body any) *http.Request {
		return rig.caller.presenting(t, method, path, personBroker, body)
	}}}
	sharedAgent := unreadableRowCaller{name: "the shared agent token, naming another session", namesSession: true, scopeless: true, request: bearer("agent-token")}
	agents := []unreadableRowCaller{sharedAgent, {name: "a service-account token of the bare issuer, naming another session", namesSession: true, scopeless: true, offRoute: true,
		request: bearer(issuer.mint(t, serviceTokenAudience))}}
	readers := []unreadableRowCaller{browser, personalToken}
	var callerNames []string
	for _, caller := range slices.Concat(persons, agents) {
		callerNames = append(callerNames, caller.name)
	}
	t.Logf("the writes of the unreadable-rows tests that the outer sight hold answers, read from the mounted route table:\n%s"+
		"the callers it holds there, none of them a project-scoped, limited or delegated token, an administrator, an access account or a privacy store:\n\t%s",
		list.String(), strings.Join(callerNames, "\n\t"))
	if len(kept) == 0 {
		t.Fatal("the mounted route table puts no write that keeps keys behind the outer sight hold")
	}

	var pairs []outerSightKeyPair
	add := func(writes []unreadableRowWrite, rows []unreadableRowSeeded, missing bool, callers func(unreadableRowWrite) []unreadableRowCaller) {
		for index, write := range writes {
			if held, _ := outerSightHolds(t, rig.served, mounted, write); held {
				pairs = append(pairs, outerSightKeyPair{write: write, row: rows[index], callers: callers(write), missing: missing})
			}
		}
	}
	add(outer, seeds.seed(outer, private), true, func(write unreadableRowWrite) []unreadableRowCaller {
		if write.missing == apicode.ResultNotFound {
			return persons
		}
		return slices.Concat(persons, agents)
	})
	onlyReaders := func(unreadableRowWrite) []unreadableRowCaller { return readers }
	storedWrites, storedRows := seeds.stored(private)
	add(storedWrites, storedRows, true, onlyReaders)
	orderWrites, orderRows := seeds.order(private)
	add(orderWrites, orderRows, false, onlyReaders)
	sharedWrites, sharedRows := seeds.sharedHidden(private)
	add(sharedWrites, sharedRows, true, func(unreadableRowWrite) []unreadableRowCaller { return []unreadableRowCaller{sharedAgent} })
	noProjectWrites, noProjectRows := seeds.noProject(private, seeds.fileOf(unreadableRowConversation))
	add(noProjectWrites, noProjectRows, true, onlyReaders)
	seeds.sessions()
	refusedPartyWrites, refusedPartyRows, _, _ := seeds.refusedParty(private)
	add(refusedPartyWrites, refusedPartyRows, true, onlyReaders)

	sender := &unreadableRowSender{rig: rig, missing: uuid.NewString()}
	keptRows := seeds.seed(kept, private)
	keeps := make([][]string, len(kept))
	var keptKeys []string
	for index, write := range kept {
		row := keptRows[index]
		for _, keeper := range readers {
			key := uuid.NewString()
			keeps[index] = append(keeps[index], key)
			keptKeys = append(keptKeys, key)
			for _, sent := range []struct{ what, id, key string }{{"a full id no row holds", sender.missing, uuid.NewString()}, {"the row " + row.id, row.id, key}} {
				answer, statements := outerSightKeySend(t, sender, keeper, write, sent.id, row.ifMatch, sent.key)
				what := write.route + ", " + keeper.name + " on " + sent.what + " while " + privateTestProject + " was public, under the key " + sent.key
				if got := answer.Header().Get(contracts.IdempotencyKeyHeader); got != sent.key {
					t.Errorf("%s: %d, Idempotency-Key %q, want the key it sent: the request did not reach the keyed layer", what, answer.Code, got)
				}
				if !slices.ContainsFunc(statements, func(statement requestTraceStatement) bool { return outerSightKeyTable.MatchString(statement.sql) }) {
					t.Errorf("%s: the tracer saw none of its %d statements on request_keys, want the keyed layer's: the probe does not see the keyed layer", what, len(statements))
				}
			}
		}
	}
	held := requestKeysNaming(t, rig.database, keptKeys...)
	for _, key := range keptKeys {
		if held[key] == "" {
			t.Errorf("request_keys holds no row of the key %q kept while %s was public", key, privateTestProject)
		}
	}
	rig.makePrivate(t)

	for _, pair := range pairs {
		t.Run(pair.write.route, func(t *testing.T) {
			status, code, message := 0, "", ""
			for _, caller := range pair.callers {
				if pair.missing {
					status, code, message = pair.write.missingAnswer(caller)
				}
				const what = "a request under a fresh Idempotency-Key"
				missingKey, rowKey := uuid.NewString(), uuid.NewString()
				absent, absentStatements := outerSightKeySend(t, sender, caller, pair.write, sender.missing, pair.row.ifMatch, missingKey)
				hidden, hiddenStatements := outerSightKeySend(t, sender, caller, pair.write, pair.row.id, pair.row.ifMatch, rowKey)
				sender.answers(t, caller, pair.write, what, pair.row, absent, hidden, status, code, message)
				requireOuterSightKeyUnread(t, pair.write.route+", "+caller.name+", "+what,
					outerSightKeySent{missingKey, absent, absentStatements}, outerSightKeySent{rowKey, hidden, hiddenStatements})
				if named := requestKeysNaming(t, rig.database, missingKey, rowKey); len(named) != 0 {
					t.Errorf("%s, %s, %s: request_keys holds rows naming its keys: %v, want none: the outer sight hold answers before the keyed layer keeps a key",
						pair.write.route, caller.name, what, named)
				}
			}
		})
	}
	for index, write := range kept {
		t.Run(write.route+", repeated under a kept key", func(t *testing.T) {
			row := keptRows[index]
			for at, keeper := range readers {
				key := keeps[index][at]
				for _, caller := range readers {
					what := "a repeat under the key " + key + " that " + keeper.name + " kept while " + privateTestProject + " was public"
					missingKey := uuid.NewString()
					absent, absentStatements := outerSightKeySend(t, sender, caller, write, sender.missing, row.ifMatch, missingKey)
					repeat, repeatStatements := outerSightKeySend(t, sender, caller, write, row.id, row.ifMatch, key)
					status, code, message := write.missingAnswer(caller)
					sender.answers(t, caller, write, what, row, absent, repeat, status, code, message)
					requireOuterSightKeyUnread(t, write.route+", "+caller.name+", "+what,
						outerSightKeySent{missingKey, absent, absentStatements}, outerSightKeySent{key, repeat, repeatStatements})
					if now := requestKeysNaming(t, rig.database, key)[key]; now != held[key] {
						t.Errorf("%s, %s, %s: the kept key's row changed:\nbefore %s\nafter  %s\nwant it as it was: the outer sight hold answers before the keyed layer",
							write.route, caller.name, what, held[key], now)
					}
					if named := requestKeysNaming(t, rig.database, missingKey); len(named) != 0 {
						t.Errorf("%s, %s, %s: request_keys holds rows naming the fresh key %q: %v, want none", write.route, caller.name, what, missingKey, named)
					}
				}
			}
		})
	}
}

func outerSightHolds(t *testing.T, served *server, mounted map[string]apiRoute, write unreadableRowWrite) (bool, string) {
	t.Helper()
	name := write.method + " " + write.path
	route, found := mounted[name]
	switch {
	case !found:
		t.Fatalf("the server mounts no route %s", name)
	case route.Sight != sightPath:
		return false, "classed " + route.Sight.String() + ", not " + sightPath.String()
	case callerKindFactsOf(route.Caller.Kind).browserLate:
		t.Fatalf("%s refuses a browser sign-in late: the outer sight hold hands one on there", name)
	case served.heldByTheHiddenTargetCheck(route):
		return false, "the hidden-target check holds its rows, not the outer sight hold"
	}
	return true, "classed " + sightPath.String() + " with no hidden-target check"
}

func outerSightKeepsKeys(write unreadableRowWrite) bool {
	return !write.v1() || write.method == http.MethodPost || write.method == http.MethodPatch
}

func outerSightKeySend(t *testing.T, sender *unreadableRowSender, caller unreadableRowCaller, write unreadableRowWrite, id, ifMatch, key string) (*httptest.ResponseRecorder, []requestTraceStatement) {
	t.Helper()
	trace := &requestTrace{}
	traced := caller
	traced.request = func(t *testing.T, method, path string, body any) *http.Request {
		request := caller.request(t, method, path, body)
		return request.WithContext(context.WithValue(request.Context(), requestTraceKey{}, trace))
	}
	header := unreadableRowKeyed(key)
	if ifMatch != "" {
		header.Set("If-Match", ifMatch)
	}
	return sender.sendWith(t, traced, write, write.body, id, header), trace.read()
}

func requireOuterSightKeyUnread(t *testing.T, what string, sent ...outerSightKeySent) {
	t.Helper()
	for _, each := range sent {
		header := each.answer.Header()
		if key, replayed := header.Get(contracts.IdempotencyKeyHeader), header.Get(contracts.IdempotencyReplayedHeader); key != "" || replayed != "" {
			t.Errorf("%s, under the key %q: answered Idempotency-Key %q and Idempotency-Replayed %q, want neither: the outer sight hold answers before the keyed layer",
				what, each.key, key, replayed)
		}
		for _, statement := range each.statements {
			if outerSightKeyTable.MatchString(statement.sql) {
				t.Errorf("%s, under the key %q: the server ran %q, want no statement on request_keys: the outer sight hold answers before the keyed layer looks up, claims or keeps a key",
					what, each.key, strings.Join(strings.Fields(statement.sql), " "))
			}
		}
	}
}
