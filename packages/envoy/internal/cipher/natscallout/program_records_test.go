//go:build unix

package natscallout

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/programrecords"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/program"
)

const (
	recordedTopic     = "notifications.team.program.billing"
	unrecordedAccount = "system:serviceaccount:billing:no-record"
	aLaterDispatch    = `"dispatch":{"publish":{"allow":["example.later.>"],"deny":[]},"subscribe":{"allow":["example.later.>"],"deny":[]}}`
)

func recordsFile(t *testing.T, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "program-records.json")
	require.NoError(t, os.WriteFile(path, []byte(text), 0o600))
	return path
}

func recordOfTheProgram(parts string) string {
	return `{"everyone":{"follow":["notifications.>"]},"programs":[{"issuer":"` + programCluster + `","account":"` + programAccount + `"` + parts + `}]}`
}

func repliesOf(t *testing.T, account string) nats.Option {
	t.Helper()
	name, err := program.Name(programCluster, account)
	require.NoError(t, err)
	contextID, err := program.Rights(name).ContextID(name)
	require.NoError(t, err)
	prefix, err := native.SessionServiceReplyPrefix(name, contextID)
	require.NoError(t, err)
	return nats.CustomInboxPrefix(prefix)
}

func connectProgram(t *testing.T, url, account string, errs chan<- error) (*nats.Conn, error) {
	t.Helper()
	conn, err := nats.Connect(url, nats.UserInfo(natscred.ProgramUser, signedFor(t, programCluster, account)), repliesOf(t, account),
		nats.Timeout(testwait.UntilGiveUp(t)), nats.NoReconnect(),
		nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) { errs <- err }))
	if err == nil {
		t.Cleanup(conn.Close)
	}
	return conn, err
}

func TestARecordLetsAProgramPublishWhereTheLogStands(t *testing.T) {
	t.Parallel()
	keys := testnats.NewCalloutKeys(t)
	adminSeed, admin := testnats.User(t)
	url := testnats.StartWithCallout(t, keys, testnats.StaticUser{NKey: admin, Publish: []string{">"}, Subscribe: []string{">"}})
	log, err := testnats.ConnectSeed(t, url, adminSeed)
	require.NoError(t, err)
	t.Cleanup(log.Close)
	testnats.CreateStreamOn(t, log, nats.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.team.>"}, Storage: nats.MemoryStorage})
	stored, err := log.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)

	settings := serviceSettings(t, url, keys)
	settings.Services, settings.Programs = []config.NATSService{operatorEntry}, examplePrograms()
	settings.ProgramRecordsFile = recordsFile(t, recordOfTheProgram(`,"publish":["`+recordedTopic+`"]`))
	now, tokens := time.Now(), map[string]platformToken{}
	for _, account := range []string{programAccount, unrecordedAccount} {
		tokens[signedFor(t, programCluster, account)] = platformToken{account: account, issued: now, expiry: now.Add(time.Hour)}
	}
	startServiceWith(t, settings, programSignInDeps(t, tokens), Decide)

	errs := make(chan error, 8)
	recorded, err := connectProgram(t, url, programAccount, errs)
	require.NoError(t, err)
	js, err := recorded.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	_, err = js.Publish(recordedTopic, []byte("a report"))
	require.NoError(t, err)
	kept, err := stored.GetLastMsg(bus.Stream, recordedTopic)
	require.NoError(t, err)
	require.Equal(t, "a report", string(kept.Data))
	const other = "notifications.team.deploys"
	require.NoError(t, recorded.Publish(other, []byte("a report")))
	awaitViolation(t, errs, "Publish", other)

	_, err = connectProgram(t, url, unrecordedAccount, errs)
	require.ErrorIs(t, err, nats.ErrAuthorization, "a program without such a record gets in where the log stands")
}

func nameOfTheProgram(t *testing.T) string {
	t.Helper()
	name, err := program.Name(programCluster, programAccount)
	require.NoError(t, err)
	return name
}

func grantOfEachProgram(t *testing.T) natsgrant.Permissions {
	t.Helper()
	name := nameOfTheProgram(t)
	contextID, err := program.Rights(name).ContextID(name)
	require.NoError(t, err)
	grant, err := natsgrant.Program(name, contextID)
	require.NoError(t, err)
	return grant
}

func readsRecords(t *testing.T, deps *Deps, file string, services ...config.NATSService) *programrecords.Source {
	t.Helper()
	source, err := openRecords(Settings{ProgramRecordsFile: file, Services: services}, *deps, func(Deps) error { return nil })
	require.NoError(t, err)
	deps.records = latestOf(source)
	return source
}

func signsInAt(t *testing.T, deps Deps, tags ...string) (Decision, error) {
	t.Helper()
	req := programRequest(signedFor(t, programCluster, programAccount))
	req.ServerTags, deps.NeedsLayout = tags, slices.Contains(tags, nativeTag)
	deps.ServiceToken = programDeps(identity.Caller{
		Account: inCluster(programAccount), Pod: "pod-uid", IssuedAt: req.Received, Expiry: req.Received.Add(time.Hour),
	}).ServiceToken
	return Decide(t.Context(), deps, nil, req)
}

func TestARecordGivesItsRightsOnlyWhereTheLogStands(t *testing.T) {
	t.Parallel()
	const read = "notifications.team.deploys"
	rights := natsgrant.ProgramRights{Publish: []string{recordedTopic}, Consumers: []string{read}}
	none := natsgrant.ProgramRights{}
	for _, row := range []struct {
		name, parts string
		tags        []string
		onTheLog    natsgrant.ProgramRights
		account     string
		refused     bool
	}{
		{"both rights", `,"publish":["` + recordedTopic + `"],"consumers":["` + read + `"]`, nil, rights, "", false},
		{"only a consumer", `,"consumers":["` + read + `"]`, nil, natsgrant.ProgramRights{Consumers: []string{read}}, "", false},
		{"both rights at the new servers", `,"publish":["` + recordedTopic + `"],"consumers":["` + read + `"]`, []string{nativeTag}, none, natslayout.ProgramsAccount, false},
		{"both rights at a step with a place for no program", `,"publish":["` + recordedTopic + `"]`, []string{firstHoldTag}, none, "", true},
		{"a right to follow, which the read service gives", `,"follow":["` + read + `"]`, nil, none, "", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			deps := Deps{programs: examplePrograms()}
			readsRecords(t, &deps, recordsFile(t, recordOfTheProgram(row.parts)))
			decision, err := signsInAt(t, deps, row.tags...)
			if row.refused {
				var refused *Refusal
				require.ErrorAs(t, err, &refused)
				require.Equal(t, labelNoAccount, refused.Label)
				return
			}
			require.NoError(t, err)
			want := grantOfEachProgram(t)
			want.Publish = append(want.Publish, row.onTheLog.PublishEntries(nameOfTheProgram(t))...)
			require.Equal(t, want, decision.Grant)
			require.Equal(t, row.account, decision.Account)
		})
	}
}

func TestAGoogleAccountOfTheStacksOwnIssuerHasTheRightsOfItsRecord(t *testing.T) {
	t.Parallel()
	const standIn = "http://127.0.0.1:8080"
	settings := Settings{ProgramRecordsFile: recordsFile(t, `{"everyone":{"follow":[]},"programs":[{"issuer":"`+standIn+`","account":"`+googleProgram+`","publish":["`+recordedTopic+`"]}]}`)}
	fits := func(Deps) error { return nil }
	_, err := openRecords(settings, Deps{}, fits)
	require.ErrorContains(t, err, "signs no token of this account", "a stack whose Google tokens all come from Google")

	settings.GoogleIssuer = standIn
	source, err := openRecords(settings, Deps{}, fits)
	require.NoError(t, err)
	req := programRequest(signedFor(t, standIn, googleProgram))
	req.ServerTags = nil
	deps := programDeps(identity.Caller{
		Account: identity.Account{Kind: google.Kind, Address: googleProgram}, Issuer: standIn, IssuedAt: req.Received, Expiry: req.Received.Add(time.Hour),
	})
	deps.NeedsLayout, deps.records = false, latestOf(source)
	decision, err := Decide(t.Context(), deps, nil, req)
	require.NoError(t, err)
	require.Contains(t, decision.Grant.Publish, recordedTopic)
}

func TestARunningLoginGivesWhatTheFileGaveLast(t *testing.T) {
	t.Parallel()
	file := recordsFile(t, recordOfTheProgram(`,"publish":["`+recordedTopic+`"]`))
	deps := Deps{programs: examplePrograms()}
	source := readsRecords(t, &deps, file)
	each := grantOfEachProgram(t).Publish
	publishes := func(step, topic string) {
		t.Helper()
		source.Reread()
		decision, err := signsInAt(t, deps)
		require.NoError(t, err, step)
		require.Equal(t, append(slices.Clone(each), topic), decision.Grant.Publish, step)
	}
	write := func(text string) { require.NoError(t, os.WriteFile(file, []byte(text), 0o600)) }

	publishes("the first file", recordedTopic)
	write(recordOfTheProgram(`,"publish":["notifications.agent.ses_a"]`))
	publishes("a refused file", recordedTopic)
	write(strings.TrimSuffix(recordOfTheProgram(`,"publish":["notifications.team.program.next"]`), "}") + "," + aLaterDispatch + "}")
	publishes("a right of Dispatch that only a later release has", recordedTopic)
	require.NoError(t, os.Remove(file))
	publishes("no file", recordedTopic)
	write(recordOfTheProgram(`,"publish":["notifications.team.program.next"]`))
	publishes("another topic", "notifications.team.program.next")
	write(recordOfTheProgram(""))
	source.Reread()
	_, err := signsInAt(t, deps)
	var refused *Refusal
	require.ErrorAs(t, err, &refused, "a right that the file takes back is gone at the next sign-in")
	require.Equal(t, labelNoAccount, refused.Label)
}

func dispatchOf(machineID string) config.NATSService {
	return config.NATSService{Kind: config.NATSDispatch, MachineID: machineID, AllProjects: true, Account: inCluster("system:serviceaccount:example-ns:" + machineID)}
}

func recordOfDispatch(t *testing.T, edit func(*natsgrant.Permissions)) string {
	t.Helper()
	grant, err := natsgrant.ListenerEntry(natsgrant.KindDispatch, natsgrant.DispatchRecordMachineID, natslayout.StoreAccountWords(), true, nil)
	require.NoError(t, err)
	edit(&grant)
	record, err := json.Marshal(map[string]any{"everyone": map[string]any{"follow": []string{"notifications.>"}}, "dispatch": map[string]any{
		"publish":   map[string]any{"allow": grant.Publish, "deny": append([]string{}, grant.PublishDeny...)},
		"subscribe": map[string]any{"allow": grant.Subscribe, "deny": append([]string{}, grant.SubscribeDeny...)},
	}})
	require.NoError(t, err)
	return string(record)
}

func TestDispatchHasTheRightsOfItsRecord(t *testing.T) {
	t.Parallel()
	for _, machineID := range []string{"dispatch", "dispatch-stg"} {
		t.Run(machineID, func(t *testing.T) {
			t.Parallel()
			entry, inventory := dispatchOf(machineID), protectedInventory(t, []string{"INFRA"}, []string{machineID})
			before, err := entryGrant(Deps{}, entry, "")
			require.NoError(t, err)
			givenBy := func(text string) natsgrant.Permissions {
				deps := Deps{}
				readsRecords(t, &deps, recordsFile(t, text), entry)
				grant, err := entryGrant(deps, entry, "")
				require.NoError(t, err)
				return grant
			}
			recorded := func(edit func(*natsgrant.Permissions)) natsgrant.Permissions {
				return givenBy(recordOfDispatch(t, edit))
			}
			first, err := natsgrant.FirstProgramRecords(natslayout.StoreAccountWords())
			require.NoError(t, err)
			require.Equal(t, before, givenBy(string(first)), "the file with which a stack starts")
			same := recorded(func(*natsgrant.Permissions) {})
			require.Equal(t, before, same)
			require.Equal(t, issued(inventory, Decision{Grant: before}), issued(inventory, Decision{Grant: same}))

			more := recorded(func(grant *natsgrant.Permissions) { grant.Publish = append(grant.Publish, recordedTopic) })
			require.Equal(t, append(slices.Clone(before.Publish), recordedTopic), more.Publish)
			require.Equal(t, before.PublishDeny, more.PublishDeny)
			less := recorded(func(grant *natsgrant.Permissions) { grant.Publish = grant.Publish[1:] })
			require.Equal(t, before.Publish[1:], less.Publish)
		})
	}
}

func TestNoLoginStartsWithoutTheRecordsThatItNeeds(t *testing.T) {
	t.Parallel()
	keys := testnats.NewCalloutKeys(t)
	everyone := `{"everyone":{"follow":["notifications.>"]}}`
	topics := make([]string, 16_000)
	for i := range topics {
		topics[i] = fmt.Sprintf("%q", fmt.Sprintf("%s.%05d", recordedTopic, i))
	}
	onlyRoleReplies := func(grant *natsgrant.Permissions) {
		role, err := natsgrant.RoleDispatch(natsgrant.DispatchRecordMachineID)
		require.NoError(t, err)
		grant.Subscribe = role.Subscribe
	}
	for _, row := range []struct {
		name     string
		file     string
		services []config.NATSService
		want     string
	}{
		{"no file is named", "", nil, "no file of program records says what each of them may do"},
		{"the file is not there", filepath.Join(t.TempDir(), "none"), nil, "no such file or directory"},
		{"a record that may not stand", recordsFile(t, recordOfTheProgram(`,"publish":["notifications.agent.ses_a"]`)), nil, `publish "notifications.agent.ses_a"`},
		{"a record for an account of Envoy's own", recordsFile(t, recordOfTheProgram("")), []config.NATSService{{Kind: config.NATSDaemon, Account: inCluster(programAccount), AllProjects: true}}, "the services give this account to a daemon"},
		{"a listed Dispatch has no record", recordsFile(t, everyone), []config.NATSService{dispatchOf("dispatch")}, "the services list a Dispatch"},
		{"a record that leaves a Dispatch nothing to hear", recordsFile(t, recordOfDispatch(t, onlyRoleReplies)), []config.NATSService{dispatchOf("example.dispatch")}, "an empty allow"},
		{"a right of Dispatch that this release does not have", recordsFile(t, `{"everyone":{"follow":[]},`+aLaterDispatch+`}`), []config.NATSService{dispatchOf("dispatch")}, "a record may not add it"},
		{"a record that is too long for a login", recordsFile(t, recordOfTheProgram(`,"publish":[`+strings.Join(topics, ",")+`]`)), nil, "or its program record"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			settings := serviceSettings(t, noHub, keys)
			settings.Programs, settings.ProgramRecordsFile, settings.Services = examplePrograms(), row.file, append([]config.NATSService{operatorEntry}, row.services...)
			_, err := Start(t.Context(), settings, programSignInDeps(t, nil))
			require.ErrorContains(t, err, row.want)
		})
	}
}
