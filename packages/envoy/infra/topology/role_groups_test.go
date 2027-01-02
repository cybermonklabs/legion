//go:build unix

package topology_test

import (
	"bytes"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	command "github.com/sjawhar/envoy/infra/topology"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/rolestore"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

const (
	groupsStream  = "KV_" + topology.RoleGroupsBucket
	groupsCopy    = "KV_" + topology.RoleGroupsCopyBucket
	groupsWord    = "ENVOY_COPIED_BUCKET_REPAIR"
	firstGroups   = "first:envoy_role_groups"
	groupsWritten = "stream " + groupsStream + `: set metadata.envoy_group_keys from "unwritten" to absent`
	groupsLeft    = "streams " + groupsStream + " and " + groupsCopy + " are missing and left unmade, "
)

func rowOf(t *testing.T, stream string) topology.Store {
	t.Helper()
	rows := topology.Declared()
	i := slices.IndexFunc(rows, func(row topology.Store) bool { return row.Name() == stream })
	require.NotEqual(t, -1, i, "the table has no row %s", stream)
	return rows[i]
}

func (h *commandHub) without(t *testing.T, streams ...string) {
	t.Helper()
	for _, stream := range streams {
		require.NoError(t, h.admin.DeleteStream(stream, nats.Context(testwait.Context(t))))
	}
}

func groupSubject(stream, key string) string {
	return "$KV." + strings.TrimPrefix(stream, "KV_") + "." + key
}

func (h *commandHub) groupRecord(t *testing.T, stream, key string) []byte {
	t.Helper()
	stored, err := h.admin.GetLastMsg(stream, groupSubject(stream, key), nats.Context(testwait.Context(t)))
	if errors.Is(err, nats.ErrMsgNotFound) {
		return nil
	}
	require.NoError(t, err)
	return stored.Data
}

func (h *commandHub) requireNoStream(t *testing.T, stream string) {
	t.Helper()
	_, err := h.admin.StreamInfo(stream, nats.Context(testwait.Context(t)))
	require.ErrorIs(t, err, nats.ErrStreamNotFound, stream)
}

func (h *commandHub) requireNoRoleStore(t *testing.T) {
	t.Helper()
	for _, name := range natsgrant.RoleServiceStores() {
		h.requireNoStream(t, name)
	}
}

func besideGroups() []string {
	return slices.DeleteFunc(namesOf(topology.Declared()), func(name string) bool {
		return name == groupsStream || name == groupsCopy || !slices.Contains(natsgrant.RoleServiceStores(), name)
	})
}

func (h *commandHub) output(t *testing.T, word string, args ...string) []string {
	t.Helper()
	t.Setenv(groupsWord, word)
	var stdout, stderr bytes.Buffer
	require.Equal(t, 0, command.Command(testwait.Context(t), h.args(args[0], args[1:]...), &stdout, &stderr), stderr.String())
	require.Empty(t, stderr.String())
	return lines(stdout.String())
}

// For the first time a run makes the stores that the role service opens, with the rights of its own login. It marks
// the first store of the groups, writes each record into both stores, and only then takes the mark out: a listener
// that finds a store without the mark and without a record serves no role at all. The other stores come last, since a
// run that finds one of them without the groups takes the groups for lost.
//
//nolint:paralleltest // it sets the environment, and each three-member cluster runs alone in the shared issue pod.
func TestAFirstRunMakesTheStoresThatTheRoleServiceOpens(t *testing.T) {
	h := startHub(t, calloutBinary(t), false, "")
	h.without(t, groupsStream, groupsCopy)
	watch := h.watchWrites(t)
	for _, stream := range []string{groupsStream, groupsCopy} {
		sub, err := watch.conn.ChanSubscribe(groupSubject(stream, ">"), watch.messages)
		require.NoError(t, err)
		t.Cleanup(func() { _ = sub.Unsubscribe() })
	}
	require.NoError(t, watch.conn.FlushWithContext(testnats.Context(t)))

	printed := h.output(t, "create:envoy_role_groups,envoy_role_groups_copy,"+firstGroups, "apply", "--set", "one")
	for _, name := range natsgrant.RoleServiceStores() {
		require.Contains(t, printed, "made stream "+name)
	}
	require.Contains(t, printed, groupsWritten)
	ofRoles := slices.DeleteFunc(watch.take(t), func(subject string) bool { return !strings.Contains(strings.ToLower(subject), "envoy_role_") })
	var others []string
	for _, name := range besideGroups() {
		others = append(others, "$JS.API.STREAM.CREATE."+name)
	}
	require.Len(t, others, 7)
	require.Equal(t, append([]string{
		"$JS.API.STREAM.CREATE." + groupsStream, "$JS.API.STREAM.CREATE." + groupsCopy,
		"$KV.envoy_role_groups.group.small", "$KV.envoy_role_groups_copy.group.small",
		"$KV.envoy_role_groups.group.rest", "$KV.envoy_role_groups_copy.group.rest",
		"$JS.API.STREAM.UPDATE." + groupsStream,
	}, others...), ofRoles)
	for _, key := range []string{bus.RoleGroupSmall, bus.RoleGroupRest} {
		first := h.groupRecord(t, groupsStream, key)
		require.Equal(t, string(first), string(h.groupRecord(t, groupsCopy, key)))
		written, err := roles.DecodeGroup(key, first)
		require.NoError(t, err)
		require.Equal(t, roles.GroupListener, written.Side)
	}

	require.Equal(t, []string{logHolds}, h.output(t, firstGroups, "apply", "--set", "one"))
	require.Empty(t, watch.take(t))

	opened, end, err := rolestore.Open(testwait.Context(t), h.adminConn, h.adminConn, rolestore.NewSeen(time.Now), roleservice.NewSignals(metrics.New()), slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	t.Cleanup(end)
	groups, err := opened.Groups.Read(testwait.Context(t))
	require.NoError(t, err)
	require.Equal(t, roleservice.SideListener, groups.Rest.Side)
}

// A run never decides by itself that a hub gets the role groups for the first time: after a group has moved to the
// role service, a new record that names the listener gives each of its roles a second holder. A lost store comes back
// empty while the other one stands, since the role service copies the records.
//
//nolint:paralleltest // it sets the environment, and each three-member cluster runs alone in the shared issue pod.
func TestARunWithoutTheWordWritesNoRecordOfTheRoleGroups(t *testing.T) {
	h := startHub(t, calloutBinary(t), false, "")
	moved, err := roles.EncodeGroup(bus.RoleGroupRest, roles.Group{Side: roles.GroupService, Number: uint64(time.Now().Unix())})
	require.NoError(t, err)
	_, err = h.admin.Publish(groupSubject(groupsCopy, bus.RoleGroupRest), moved, nats.Context(testwait.Context(t)))
	require.NoError(t, err)
	h.without(t, groupsStream)
	for _, word := range []string{"", firstGroups} {
		h.output(t, word, "apply")
		require.Nil(t, h.groupRecord(t, groupsStream, bus.RoleGroupRest))
		require.Equal(t, string(moved), string(h.groupRecord(t, groupsCopy, bus.RoleGroupRest)))
	}

	h.without(t, groupsStream, groupsCopy)
	for word, count := range map[string]int{"apply": 2, "check": 1} {
		printed := h.output(t, "", word)
		require.Len(t, printed, count)
		require.Contains(t, printed[count-1], groupsLeft)
		require.Contains(t, printed[count-1], groupsWord+"="+firstGroups)
		h.requireNoStream(t, groupsStream)
		h.requireNoStream(t, groupsCopy)
	}

	printed := h.output(t, "", "apply", "--set", "one")
	require.Contains(t, printed[len(printed)-1], groupsLeft)
	h.requireNoRoleStore(t)
	printed = h.output(t, firstGroups, "apply", "--set", "one")
	for _, name := range natsgrant.RoleServiceStores() {
		require.Contains(t, printed, "made stream "+name)
	}
}

// On one set of servers the word can stand in every run: once another store of the role service stands, no run makes
// the lost groups again, since a new record would give the roles of a moved group a second holder. That holds also for
// a run without --set, which has no row of the others.
//
//nolint:paralleltest // it sets the environment, and each three-member cluster runs alone in the shared issue pod.
func TestARunOverOneSetMakesLostRoleGroupsNeverAgain(t *testing.T) {
	h := startHub(t, calloutBinary(t), false, "")
	h.without(t, groupsStream, groupsCopy)
	h.output(t, firstGroups, "apply", "--set", "one")
	h.settle(t, defaultRows()...)
	h.without(t, groupsStream, groupsCopy)
	for _, word := range []string{"", firstGroups} {
		t.Setenv(groupsWord, word)
		got := h.run(t, "apply", "--set", "one")
		require.Equal(t, 1, got.code)
		require.Empty(t, got.stdout)
		named := lines(got.stderr)
		require.Len(t, named, 2)
		require.Contains(t, named[0], "stream "+groupsStream+" is missing: another store of the role service stands")
		require.Contains(t, named[1], "stream "+groupsCopy+" is missing: another store of the role service stands")
		require.Equal(t, setRun{code: 1, stdout: []string{"stream " + groupsStream + " is missing", "stream " + groupsCopy + " is missing"}}, h.run(t, "check", "--set", "one"))
		h.requireNoStream(t, groupsStream)
		h.requireNoStream(t, groupsCopy)

		for _, run := range []string{"apply", "check"} {
			got := h.run(t, run)
			require.Equal(t, 1, got.code, "%s without --set", run)
			said := strings.Join(got.stdout, "\n") + got.stderr
			require.Contains(t, said, "stream "+groupsStream+" is missing", "%s without --set", run)
			require.Contains(t, said, "stream "+groupsCopy+" is missing", "%s without --set", run)
			h.requireNoStream(t, groupsStream)
			h.requireNoStream(t, groupsCopy)
		}
	}

	h.without(t, besideGroups()...)
	require.Contains(t, h.output(t, firstGroups, "apply", "--set", "one"), groupsWritten)
}

// A run that finds the mark of a first run that broke off writes the records before it takes the mark out. Where it
// cannot, it makes no other store of the role service, so that the next run still can.
//
//nolint:paralleltest // it sets the environment, and each three-member cluster runs alone in the shared issue pod.
func TestARunWritesTheGroupsThatABrokenOneLeftUnwritten(t *testing.T) {
	h := startHub(t, calloutBinary(t), false, "")
	rows := func(mark func(*nats.StreamConfig)) []nats.StreamConfig {
		first, copied := rowOf(t, groupsStream).Config(), rowOf(t, groupsCopy).Config()
		first.Metadata = map[string]string{topology.RoleGroupKeysMetadataKey: topology.RoleGroupKeysUnwritten}
		mark(&first)
		return []nats.StreamConfig{first, copied}
	}
	leave := func(configs ...nats.StreamConfig) {
		for _, config := range configs {
			_, err := h.admin.AddStream(&config, nats.Context(testwait.Context(t)))
			require.NoError(t, err)
			testnats.AwaitStreamCopies(t, h.admin, config.Name, 3)
		}
	}
	marked := rows(func(*nats.StreamConfig) {})
	h.without(t, groupsStream, groupsCopy)

	for _, word := range []string{"", firstGroups} {
		for _, row := range []struct {
			left []nats.StreamConfig
			want []string
		}{
			{marked[:1], []string{"made stream " + groupsCopy, groupsWritten}},
			{marked, []string{groupsWritten}},
		} {
			leave(row.left...)
			require.Equal(t, row.want, h.output(t, word, "apply", "--stores", groupsStream+","+groupsCopy))
			for _, stream := range []string{groupsStream, groupsCopy} {
				require.NotEmpty(t, h.groupRecord(t, stream, bus.RoleGroupSmall))
				require.NotEmpty(t, h.groupRecord(t, stream, bus.RoleGroupRest))
			}
			h.without(t, groupsStream, groupsCopy)
		}
	}

	leave(rows(func(config *nats.StreamConfig) { config.DenyPurge = true })...)
	t.Setenv(groupsWord, firstGroups)
	got := h.run(t, "apply", "--set", "one")
	require.Equal(t, 1, got.code)
	require.Contains(t, got.stderr, "stream "+groupsStream+": deny_purge is true, declared false")
	require.Nil(t, h.groupRecord(t, groupsStream, bus.RoleGroupRest))
	for _, name := range besideGroups() {
		h.requireNoStream(t, name)
	}
	h.without(t, groupsStream, groupsCopy)
	leave(marked...)
	printed := h.output(t, "", "apply", "--set", "one")
	require.Contains(t, printed, groupsWritten)
	for _, name := range besideGroups() {
		require.Contains(t, printed, "made stream "+name)
	}
}

//nolint:paralleltest // it sets the environment.
func TestTheRoleGroupsAreTakenTogetherAndByTheirOwnWord(t *testing.T) {
	for _, row := range []struct {
		name, word, want string
		args             []string
	}{
		{"one of the two stores", "", "only together", []string{"--stores", groupsCopy}},
		{"another store", "first:envoy_role_leases", firstGroups, nil},
		{"a word before it without a comma", "create" + firstGroups, firstGroups, nil},
		{"a word behind it", firstGroups + ",create", firstGroups, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Setenv(groupsWord, row.word)
			var stdout, stderr bytes.Buffer
			args := append([]string{"apply", "--servers", "nats://127.0.0.1:1", "--token-file", "none"}, row.args...)
			require.Equal(t, 2, command.Command(t.Context(), args, &stdout, &stderr))
			require.Contains(t, strings.SplitN(stderr.String(), "\n", 2)[0], row.want)
			require.Empty(t, stdout.String())
		})
	}
}
