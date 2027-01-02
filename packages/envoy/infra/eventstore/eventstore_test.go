package eventstore_test

import (
	"context"
	"crypto/rand"
	"encoding/xml"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/eventstoreaccess"
	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/eventstore"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsurl"
	"github.com/sjawhar/envoy/testexec"
)

var testPasswords = eventstore.Passwords{
	Schema: "schemaPassword0", BusWriter: "connectPassword0", Reader: "readPassword0", DispatchReader: "dispatchPassword0",
}

func readGolden(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	require.NoError(t, err)
	return string(b)
}

func TestTheServersFilesMatchTheirGoldens(t *testing.T) {
	t.Parallel()
	require.Equal(t, readGolden(t, "config.d-legion.xml.golden"), eventstore.ConfigXML())
	require.Equal(t, readGolden(t, "users.d-users.xml.golden"), eventstore.UsersXML(testPasswords))
	require.Equal(t, readGolden(t, "access-sync.sh.golden"), eventstore.AccessSync())
}

type node struct {
	XMLName xml.Name
	Attrs   []xml.Attr `xml:",any,attr"`
	Text    string     `xml:",chardata"`
	Nodes   []node     `xml:",any"`
}

func parseXML(t *testing.T, document string) node {
	t.Helper()
	var root node
	require.NoError(t, xml.Unmarshal([]byte(document), &root))
	return root
}

func child(t *testing.T, n node, names ...string) node {
	t.Helper()
	for _, name := range names {
		var found []node
		for _, c := range n.Nodes {
			if c.XMLName.Local == name {
				found = append(found, c)
			}
		}
		require.Len(t, found, 1, "one <%s> under <%s>", name, n.XMLName.Local)
		n = found[0]
	}
	return n
}

func (n node) attr(name string) string {
	for _, a := range n.Attrs {
		if a.Name.Local == name {
			return a.Value
		}
	}
	return ""
}

func (n node) names() []string {
	names := make([]string, len(n.Nodes))
	for i, c := range n.Nodes {
		names[i] = c.XMLName.Local
	}
	return names
}

func (n node) texts() []string {
	texts := make([]string, len(n.Nodes))
	for i, c := range n.Nodes {
		texts[i] = c.Text
	}
	return texts
}

func TestUsersXMLLimitsDefaultToLoopback(t *testing.T) {
	t.Parallel()
	def := child(t, parseXML(t, eventstore.UsersXML(testPasswords)), "users", "default")
	networks := child(t, def, "networks")
	require.Equal(t, "replace", networks.attr("replace"), "a merge would keep the image's ::/0 beside loopback")
	require.Equal(t, []string{"ip", "ip"}, networks.names())
	require.Equal(t, []string{"127.0.0.1", "::1"}, networks.texts())
	require.Equal(t, "1", child(t, def, "access_management").Text, "default reads system.roles and reloads users")
	require.Equal(t, []string{"networks", "access_management"}, def.names(), "default keeps the image's password and profile")
}

func TestUsersXMLHoldsEachLoginsDigestAndGrants(t *testing.T) {
	t.Parallel()
	document := eventstore.UsersXML(testPasswords)
	users := child(t, parseXML(t, document), "users")
	require.Equal(t, []string{"default", eventstore.SchemaUser, eventstore.BusWriterUser, eventstore.ReaderUser, eventstore.DispatchReaderUser}, users.names())
	for _, login := range []struct {
		name, password string
		grants         []string
	}{
		{eventstore.SchemaUser, testPasswords.Schema, []string{
			"GRANT SELECT, INSERT, CREATE TABLE, CREATE VIEW, ALTER TABLE, ALTER VIEW, DROP TABLE, DROP VIEW ON events.* WITH GRANT OPTION",
			"GRANT CREATE ROLE, CLUSTER ON *.*",
			"GRANT ALTER ROLE ON " + eventstoreaccess.RoleReader,
			"GRANT ALTER ROLE ON " + eventstoreaccess.RoleDispatchReader,
		}},
		{eventstore.BusWriterUser, testPasswords.BusWriter, []string{"GRANT INSERT, SELECT ON events.bus_in"}},
		{eventstore.ReaderUser, testPasswords.Reader, []string{"GRANT " + eventstoreaccess.RoleReader}},
		{eventstore.DispatchReaderUser, testPasswords.DispatchReader, []string{"GRANT " + eventstoreaccess.RoleDispatchReader}},
	} {
		user := child(t, users, login.name)
		require.Equal(t, eventstore.PasswordDigest(login.password), child(t, user, "password_sha256_hex").Text, login.name)
		require.Regexp(t, `^[0-9a-f]{64}$`, child(t, user, "password_sha256_hex").Text, login.name)
		require.NotContains(t, document, login.password, "the file holds no password")
		require.Equal(t, []string{"::/0"}, child(t, user, "networks").texts(), login.name)
		require.Equal(t, login.grants, child(t, user, "grants").texts(), login.name)
	}
}

func TestConfigXMLOverridesTheImagesConfig(t *testing.T) {
	t.Parallel()
	root := parseXML(t, eventstore.ConfigXML())
	require.Equal(t, "0.0.0.0", child(t, root, "listen_host").Text)
	require.Equal(t, "8123", child(t, root, "http_port").Text)
	require.Equal(t, "9000", child(t, root, "tcp_port").Text)
	for _, closed := range []string{"mysql_port", "postgresql_port"} {
		require.Equal(t, "1", child(t, root, closed).attr("remove"), closed)
	}
	require.Equal(t, "9009", child(t, root, "interserver_http_port").Text)
	require.Equal(t, "127.0.0.1", child(t, root, "interserver_http_host").Text)
	require.Equal(t, "/clickhouse/task_queue/ddl", child(t, root, "distributed_ddl", "path").Text)
	require.Equal(t, "9181", child(t, root, "keeper_server", "tcp_port").Text)
	require.Equal(t, "9181", child(t, root, "zookeeper", "node", "port").Text)
	require.Equal(t, "01", child(t, root, "macros", "shard").Text)
	require.Equal(t, eventstore.ReplicaEnv, child(t, root, "macros", "replica").attr("from_env"))
	directories := child(t, root, "user_directories")
	require.Equal(t, "replace", directories.attr("replace"))
	require.Equal(t, []string{"replicated", "users_xml"}, directories.names())
	require.Equal(t, "/clickhouse/access", child(t, directories, "replicated", "zookeeper_path").Text)
	require.Equal(t, "users.xml", child(t, directories, "users_xml", "path").Text)
	require.True(t, strings.HasPrefix(child(t, root, "keeper_server", "log_storage_path").Text, eventstore.DataDir+"/"), "Keeper's log is on the data volume")
}

func TestTheReaderRunsTelemetrysNkeyConfiguration(t *testing.T) {
	t.Parallel()
	require.Equal(t, string(eventstoreaccess.ReaderNkeyConfig), eventstore.ReaderConfig())
	require.Equal(t, []string{"run", "/etc/legion/reader/redpanda-connect.yaml"}, eventstore.ReaderArgs())

	env, err := eventstore.ReaderEnv([]string{"nats://a:4222", "nats://b:4222"}, "/seed/nats-seed", "store.ns.svc.cluster.local:9000")
	require.NoError(t, err)
	require.Equal(t, []eventstore.EnvVar{
		{Name: "LEGION_READER_NATS_URLS", Value: "nats://a:4222,nats://b:4222"},
		{Name: "LEGION_READER_NATS_NKEY_FILE", Value: "/seed/nats-seed"},
		{Name: "LEGION_READER_CLICKHOUSE_ADDRESS", Value: "store.ns.svc.cluster.local:9000"},
		{Name: "LEGION_READER_CLICKHOUSE_USER", Value: "legion_connect"},
	}, env)

	set := map[string]bool{eventstore.ReaderPasswordEnv: true}
	for _, v := range env {
		set[v.Name] = true
	}
	require.Equal(t, set, requiredReaderVariables(eventstore.ReaderConfig()))
}

func requiredReaderVariables(config string) map[string]bool {
	required := map[string]bool{}
	for _, m := range regexp.MustCompile(`\$\{(LEGION_READER_[A-Z_]+)(:[^}]*)?\}`).FindAllStringSubmatch(config, -1) {
		if m[2] == "" {
			required[m[1]] = true
		}
	}
	return required
}

type readerInputs struct {
	Input struct {
		Broker struct {
			Inputs []struct {
				Label         string         `yaml:"label"`
				NATSJetStream map[string]any `yaml:"nats_jetstream"`
			} `yaml:"inputs"`
		} `yaml:"broker"`
	} `yaml:"input"`
}

func inputsWithoutTheTokenLogin(config string) ([]string, error) {
	var parsed readerInputs
	if err := yaml.Unmarshal([]byte(config), &parsed); err != nil {
		return nil, err
	}
	want := map[string]any{"user": "${" + eventstore.ReaderNATSUserEnv + "}", "password": "${" + eventstore.ReaderNATSPasswordEnv + "}"}
	var without []string
	for _, input := range parsed.Input.Broker.Inputs {
		auth, _ := input.NATSJetStream["auth"].(map[string]any)
		if input.NATSJetStream == nil || !reflect.DeepEqual(auth, want) {
			without = append(without, input.Label)
		}
	}
	if len(parsed.Input.Broker.Inputs) != 2 {
		without = append(without, fmt.Sprintf("%d inputs in place of 2", len(parsed.Input.Broker.Inputs)))
	}
	return without, nil
}

func TestTheTokenReaderSignsInAsClickHouseWithAPasswordThePlatformSets(t *testing.T) {
	t.Parallel()
	require.Equal(t, string(eventstoreaccess.ReaderConfig), eventstore.ReaderTokenConfig())
	require.NotContains(t, eventstore.ReaderTokenConfig(), "nkey_file")
	without, err := inputsWithoutTheTokenLogin(eventstore.ReaderTokenConfig())
	require.NoError(t, err)
	require.Empty(t, without, "each of the reader's two NATS inputs signs in with the user and the password the platform sets, and nothing else")
	secondAuth := strings.LastIndex(eventstore.ReaderTokenConfig(), "          auth:\n")
	require.Positive(t, secondAuth)
	withSeed := eventstore.ReaderTokenConfig()[:secondAuth] + strings.Replace(eventstore.ReaderTokenConfig()[secondAuth:], "          auth:\n", "          auth:\n            nkey_file: /seed\n", 1)
	without, err = inputsWithoutTheTokenLogin(withSeed)
	require.NoError(t, err)
	require.Equal(t, []string{"clickhouse_ci"}, without, "control: a configuration whose second input also presents a seed")
	withoutFirst := strings.Replace(eventstore.ReaderTokenConfig(), "          auth:\n", "          unused:\n", 1)
	without, err = inputsWithoutTheTokenLogin(withoutFirst)
	require.NoError(t, err)
	require.Equal(t, []string{"clickhouse_notifications"}, without, "control: a configuration whose first input presents no password")

	env, err := eventstore.ReaderTokenEnv([]string{"nats://a:4222", "nats://b:4222"}, "store:9000")
	require.NoError(t, err)
	require.Equal(t, []eventstore.EnvVar{
		{Name: "LEGION_READER_NATS_URLS", Value: "nats://a:4222,nats://b:4222"},
		{Name: "LEGION_READER_NATS_USER", Value: natscred.ClickHouseUser},
		{Name: "LEGION_READER_CLICKHOUSE_ADDRESS", Value: "store:9000"},
		{Name: "LEGION_READER_CLICKHOUSE_USER", Value: "legion_connect"},
	}, env)

	set := map[string]bool{eventstore.ReaderPasswordEnv: true, eventstore.ReaderNATSPasswordEnv: true}
	for _, v := range env {
		set[v.Name] = true
	}
	require.Equal(t, set, requiredReaderVariables(eventstore.ReaderTokenConfig()))
}

func TestReaderEnvRefusesAURLItCannotJoin(t *testing.T) {
	t.Parallel()
	seed, _ := testnats.User(t)
	for _, row := range []struct {
		name string
		urls []string
		want string
	}{
		{"none", nil, "natsUrls needs at least one URL"},
		{"a blank URL", []string{"nats://a:4222", " "}, "natsUrls[1] is empty"},
		{"a comma", []string{"nats://a:4222,nats://b:4222"}, "natsUrls[0] contains a comma"},
		{"a control character", []string{"nats://a:4222\n"}, "natsUrls[0] contains a control character"},
		{"a seed", []string{"nats://" + seed + "@a:4222"}, "natsUrls[0] holds an nkey seed (not echoed)"},
	} {
		for name, env := range map[string]func([]string) ([]eventstore.EnvVar, error){
			"nkey": func(urls []string) ([]eventstore.EnvVar, error) {
				return eventstore.ReaderEnv(urls, "/seed", "store:9000")
			},
			"token": func(urls []string) ([]eventstore.EnvVar, error) { return eventstore.ReaderTokenEnv(urls, "store:9000") },
		} {
			t.Run(name+" "+row.name, func(t *testing.T) {
				_, err := env(row.urls)
				require.Error(t, err)
				if strings.Contains(err.Error(), seed) {
					t.Fatal("the refusal holds the URL's seed (error not shown)")
				}
				var refused *core.InputError
				require.ErrorAs(t, err, &refused)
				require.Equal(t, "natsUrls", refused.Input)
				require.ErrorContains(t, err, row.want)
			})
		}
	}
}

func TestTheTokenReaderRefusesAURLThatCannotCarryItsToken(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, url, want string }{
		{"a NATS URL with no host", "nats://:4222", natsurl.TokenHostReason},
		{"no scheme and no host", ":4222", natsurl.TokenHostReason},
		{"a TLS URL with no host", "tls://:4222", natsurl.TokenHostReason},
		{"an https URL", "https://b:4222", natsurl.TokenSchemeReason},
		{"a URL that does not parse", "nats://b:not-a-port", natsurl.UnparsedReason},
		{"a WebSocket URL after a NATS one", "ws://b:8080", natsurl.MixedReason},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, err := eventstore.ReaderTokenEnv([]string{"nats://a:4222", row.url}, "store:9000")
			var refused *core.InputError
			require.ErrorAs(t, err, &refused)
			require.Equal(t, "natsUrls", refused.Input)
			require.ErrorContains(t, err, "natsUrls[1] cannot carry the reader's token: "+row.want)
		})
	}
	_, err := eventstore.ReaderTokenEnv([]string{"nats://a:4222", "b:4222", "tls://c:4222"}, "store:9000")
	require.NoError(t, err, "control: URLs with a host, one without a scheme")
}

func readerGrant() testnats.Grant {
	return testnats.Grant{Publish: testnats.GrantRules{Allow: []string{"$JS.API.INFO"}}, Subscribe: testnats.GrantRules{Allow: []string{"_INBOX.>"}}}
}

func signIn(urls, user, password string) error {
	conn, err := natsgo.Connect(urls, natsgo.UserInfo(user, password), natsgo.NoReconnect())
	if err != nil {
		return err
	}
	conn.Close()
	return nil
}

func readerValues(env []eventstore.EnvVar) map[string]string {
	values := map[string]string{}
	for _, v := range env {
		values[v.Name] = v.Value
	}
	return values
}

func TestTheTokenReadersEnvironmentSignsInWithThePlatformsPassword(t *testing.T) {
	t.Parallel()
	token := "reader-token-" + rand.Text()
	hub := testnats.StartGranted(t, testnats.GrantedUser{User: natscred.ClickHouseUser, Password: token, Grant: readerGrant()})
	env, err := eventstore.ReaderTokenEnv([]string{hub.URL()}, "store:9000")
	require.NoError(t, err)
	values := readerValues(env)

	require.NoError(t, signIn(values[eventstore.ReaderNATSURLsEnv], values[eventstore.ReaderNATSUserEnv], token),
		"the reader's URLs and user with the platform's token as the password")
	refused := signIn(values[eventstore.ReaderNATSURLsEnv], values[eventstore.ReaderNATSUserEnv], "refused-token-"+rand.Text())
	require.Error(t, refused, "control: a token the hub does not hold")
	require.Contains(t, strings.ToLower(refused.Error()), "authorization violation")
}

func TestTheTokenReaderRefusesAURLThatCarriesACredential(t *testing.T) {
	t.Parallel()
	token, password := "reader-token-"+rand.Text(), "other-password-"+rand.Text()
	hub := testnats.StartGranted(t,
		testnats.GrantedUser{User: natscred.ClickHouseUser, Password: token, Grant: readerGrant()},
		testnats.GrantedUser{User: "other", Password: password, Grant: readerGrant()})
	host := strings.TrimPrefix(hub.URL(), "nats://")
	withCredential := "nats://other:" + password + "@" + host

	require.NoError(t, signIn(withCredential, natscred.ClickHouseUser, "refused-token-"+rand.Text()),
		"control: the NATS client signs in with the URL's credential in place of the password it is given")
	for _, row := range []struct{ name, url string }{
		{"a user name and password", withCredential},
		{"a token as the user name", password + "@" + host},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, err := eventstore.ReaderTokenEnv([]string{hub.URL(), row.url}, "store:9000")
			require.Error(t, err)
			if strings.Contains(err.Error(), password) {
				t.Fatal("the refusal holds the URL's password (error not shown)")
			}
			var refused *core.InputError
			require.ErrorAs(t, err, &refused)
			require.Equal(t, "natsUrls", refused.Input)
			require.ErrorContains(t, err, "natsUrls[1] cannot carry the reader's token: "+natsurl.TokenUserinfoReason)
		})
	}
}

func accessSyncRound(t *testing.T, databases, roles, held string) (queries []string, output string) {
	t.Helper()
	dir := t.TempDir()
	script := filepath.Join(dir, eventstore.AccessSyncFile)
	require.NoError(t, os.WriteFile(script, []byte(eventstore.AccessSync()), 0o644))
	log := filepath.Join(dir, "queries")
	client := `#!/bin/sh
for last; do :; done
printf '%s\n' "$last" >> "$QUERY_LOG"
case "$last" in
*system.databases*) echo "$FAKE_DATABASES" ;;
*system.roles*) echo "$FAKE_ROLES" ;;
*system.role_grants*) echo "$FAKE_HELD" ;;
esac
`
	require.NoError(t, testexec.WriteFile(filepath.Join(dir, "clickhouse-client"), []byte(client), 0o755))
	require.NoError(t, testexec.WriteFile(filepath.Join(dir, "sleep"), []byte("#!/bin/sh\nkill -TERM \"$PPID\"\n"), 0o755))
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/sh", script)
	cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "QUERY_LOG="+log,
		"FAKE_DATABASES="+databases, "FAKE_ROLES="+roles, "FAKE_HELD="+held)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", out)
	recorded, err := os.ReadFile(log)
	require.NoError(t, err)
	return strings.Split(strings.TrimSpace(string(recorded)), "\n"), string(out)
}

func TestAccessSyncMakesTheDatabaseAndReloadsUsersOnlyWhenNeeded(t *testing.T) {
	t.Parallel()
	const create = "CREATE DATABASE IF NOT EXISTS events ENGINE = Replicated('/clickhouse/databases/events', '{shard}', '{replica}')"
	for _, row := range []struct {
		name, databases, roles, held string
		create, reload               bool
	}{
		{"a fresh server", "0", "0", "0", true, false},
		{"before the first migration", "1", "0", "0", false, false},
		{"two roles of three", "1", "2", "0", false, false},
		{"after the first migration", "1", "3", "0", false, true},
		{"one read login holding its role", "1", "3", "1", false, true},
		{"both read logins holding their roles", "1", "3", "2", false, false},
		{"a server that does not answer", "", "", "", false, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			queries, output := accessSyncRound(t, row.databases, row.roles, row.held)
			require.Equal(t, row.create, slices.Contains(queries, create), "%q", queries)
			require.Equal(t, row.reload, slices.Contains(queries, "SYSTEM RELOAD USERS"), "%q", queries)
			require.Equal(t, row.create, strings.Contains(output, "created the database events"), output)
			require.Equal(t, row.reload, strings.Contains(output, "reloaded users.xml"), output)
		})
	}
}
