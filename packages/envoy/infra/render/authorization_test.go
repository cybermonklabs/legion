package render_test

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	envoyaws "github.com/sjawhar/envoy/infra/aws"
	"github.com/sjawhar/envoy/infra/aws/rendering"
	envoynats "github.com/sjawhar/envoy/infra/nats"
)

// keyTypes lists the keys of the struct type t as the struct tag named tag spells them, and the
// type each key holds. encoding/json names an untagged exported field by its Go name and promotes
// the keys of an embedded field, which the file's spelling check never names: so an embedded field
// is listed as a problem.
func keyTypes(path string, t reflect.Type, tag string) (map[string]reflect.Type, []string) {
	keys := map[string]reflect.Type{}
	var problems []string
	for i := range t.NumField() {
		field := t.Field(i)
		name, _, _ := strings.Cut(field.Tag.Get(tag), ",")
		switch {
		case field.Anonymous:
			problems = append(problems, path+field.Name+": an embedded field, whose keys encoding/json promotes")
			continue
		case !field.IsExported() || name == "-" || (name == "" && tag == "pulumi"):
			continue
		case name == "":
			name = field.Name
		}
		keys[name] = field.Type
	}
	return keys, problems
}

// shape names what a key holds, through pointers and slices, and the struct type of an object.
func shape(t reflect.Type) (string, reflect.Type) {
	prefix := ""
	for {
		switch t.Kind() {
		case reflect.Pointer:
			t = t.Elem()
		case reflect.Slice:
			prefix += "[]"
			t = t.Elem()
		case reflect.Struct:
			return prefix + "object", t
		default:
			return prefix + t.Kind().String(), nil
		}
	}
}

// keyDifferences lists where the keys of the Pulumi input type component and of the file's type
// file differ, through each object that both hold under one key.
func keyDifferences(path string, component, file reflect.Type) []string {
	want, differences := keyTypes(path, component, "pulumi")
	got, problems := keyTypes(path, file, "json")
	differences = append(differences, problems...)
	for _, key := range slices.Sorted(maps.Keys(want)) {
		at := path + key
		held, ok := got[key]
		if !ok {
			differences = append(differences, at+": in the schema, not in the file")
			continue
		}
		wantShape, wantObject := shape(want[key])
		gotShape, gotObject := shape(held)
		if wantShape != gotShape {
			differences = append(differences, fmt.Sprintf("%s: %s in the schema, %s in the file", at, wantShape, gotShape))
			continue
		}
		if wantObject != nil {
			differences = append(differences, keyDifferences(at+".", wantObject, gotObject)...)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(got)) {
		if _, ok := want[key]; !ok {
			differences = append(differences, path+key+": in the file, not in the schema")
		}
	}
	return differences
}

func TestTheAuthorizationFileTakesTheKeysOfAwsAuthorization(t *testing.T) {
	t.Parallel()
	require.Empty(t, keyDifferences("", reflect.TypeFor[envoyaws.AuthorizationArgs](), reflect.TypeFor[rendering.NatsAuthorization]()))

	t.Run("the comparison sees a dropped key, a respelled key, another shape and an embedded field", func(t *testing.T) {
		t.Parallel()
		type rules struct {
			Allow []string `json:"allow"`
		}
		type seeded struct {
			HasSeed bool `json:"hasSeed"`
		}
		type user struct {
			seeded
			Name              string   `json:"name"`
			NKey              string   `json:"nkey"`
			Publish           *rules   `json:"publish"`
			Subscribe         *rules   `json:"subscribe"`
			ListenerMachineID *string  `json:"listenerMachineID"`
			DispatchMachineID []string `json:"dispatchMachineId"`
			Daemon            bool     `json:"daemon"`
			ClickHouse        bool     `json:"clickHouse"`
		}
		require.Equal(t, []string{
			"users.seeded: an embedded field, whose keys encoding/json promotes",
			"users.dispatchMachineId: string in the schema, []string in the file",
			"users.githubWebhook: in the schema, not in the file",
			"users.hasSeed: in the schema, not in the file",
			"users.listenerMachineId: in the schema, not in the file",
			"users.publish.deny: in the schema, not in the file",
			"users.subscribe.deny: in the schema, not in the file",
			"users.listenerMachineID: in the file, not in the schema",
		}, keyDifferences("users.", reflect.TypeFor[envoyaws.UserArgs](), reflect.TypeFor[user]()))
	})
}

func TestPulumiAuthorizationRendersTheSameScriptAsTheAuthorizationFile(t *testing.T) {
	t.Parallel()
	const (
		configHeader = "Authorization rendering fixture."
		configPath   = "/tmp/nats-server.conf"
		member       = `{"name":"example-bus","primary":true}`
		authUser     = `{"name":"fixture-auth","nkey":"UDOLL5K64CAO7IWO3XJTHILQNTX2L4MQ7IWIAATEEPU42KK2I4QTPOT4",
			"hasSeed":true,"publish":{"allow":["$SYS._INBOX.>"]},"subscribe":{"allow":["$SYS.REQ.USER.AUTH"]}}`
		callout = `"callout":{"issuer":"AB2TCXFBYSIN24KFPVJARBN5CHCL4ZCV5SBWSONTZ2WYXS3XTAEK6S3G",
			"xkey":"XBVCTZK3PV5Y7TBIVYTDZBP3O2YGHUUL7MMENN4DTZIREJCPGLTAF6EL","serviceUser":"fixture-auth"}`
		protected = `"protectedConsumers":{"projects":["INFRA"],"listenerMachineIds":["fixture-host-machine","fixture-hooks-machine","fixture-dispatch-machine"]}`
	)
	authService := envoyaws.UserArgs{
		Name: "fixture-auth", NKey: "UDOLL5K64CAO7IWO3XJTHILQNTX2L4MQ7IWIAATEEPU42KK2I4QTPOT4", HasSeed: true,
		Publish:   &envoynats.RulesArgs{Allow: []string{"$SYS._INBOX.>"}},
		Subscribe: &envoynats.RulesArgs{Allow: []string{"$SYS.REQ.USER.AUTH"}},
	}
	calloutArgs := &envoynats.AuthCalloutArgs{
		Issuer:      "AB2TCXFBYSIN24KFPVJARBN5CHCL4ZCV5SBWSONTZ2WYXS3XTAEK6S3G",
		XKey:        "XBVCTZK3PV5Y7TBIVYTDZBP3O2YGHUUL7MMENN4DTZIREJCPGLTAF6EL",
		ServiceUser: "fixture-auth",
	}
	protectedArgs := &envoyaws.ProtectedConsumersArgs{
		Projects:           []string{"INFRA"},
		ListenerMachineIDs: []string{"fixture-host-machine", "fixture-hooks-machine", "fixture-dispatch-machine"},
	}
	type renderedField struct {
		input, fragment string
	}
	for _, row := range []struct {
		name, file    string
		authorization envoyaws.AuthorizationArgs
		contains      []renderedField
		excludes      []string
	}{
		{
			name: "static-grants",
			file: `{
				"users":[
					` + authUser + `,
					{"name":"fixture-fallback","nkey":"UDCQRANOFSHHJXENVBTXNFSRUDIUXGXPNWC5ABJFJ7GBPO27F7UIBVXD",
						"publish":{"allow":["envoy.fixture.request.>","$JS.API.STREAM.CREATE.FIXTURE"],"deny":["envoy.fixture.request.private"]},
						"subscribe":{"allow":["envoy.fixture.reply.>"],"deny":["envoy.fixture.reply.private"]}},
					{"name":"fixture-host","nkey":"UBERXOSHFHFLL7YEXXH7RYEJLK455TF4BOZLIHD5R6NF5FFISNHEXIZO","listenerMachineId":"fixture-host-machine"},
					{"name":"fixture-hooks","nkey":"UCYF4CJJNU55NFRALQXGPOAZRM5R5JBXI6OAZB2BHWJ4QTTB5XHFENDG","listenerMachineId":"fixture-hooks-machine","githubWebhook":true},
					{"name":"fixture-dispatch","nkey":"UAUK2YFQ7SM5YNV4VH6NPEKN3UZVY43S4JUE5767FR4CX76R7E7JTWYJ","dispatchMachineId":"fixture-dispatch-machine"},
					{"name":"fixture-clickhouse","nkey":"UCVLUXHFBITELHZUNIQG35K5PGQJIP6RX4LUG32L5I22JL7VGXKJQ4BV","clickHouse":true},
					{"name":"fixture-pending","hasSeed":true}
				],
				"streamsOperatorMade":true,
				"staticPublishDeny":["envoy.fixture.request.paused"],
				` + callout + `,
				` + protected + `
			}`,
			authorization: envoyaws.AuthorizationArgs{
				Users: []envoyaws.UserArgs{
					authService,
					{
						Name: "fixture-fallback", NKey: "UDCQRANOFSHHJXENVBTXNFSRUDIUXGXPNWC5ABJFJ7GBPO27F7UIBVXD",
						Publish: &envoynats.RulesArgs{
							Allow: []string{"envoy.fixture.request.>", "$JS.API.STREAM.CREATE.FIXTURE"},
							Deny:  []string{"envoy.fixture.request.private"},
						},
						Subscribe: &envoynats.RulesArgs{Allow: []string{"envoy.fixture.reply.>"}, Deny: []string{"envoy.fixture.reply.private"}},
					},
					{Name: "fixture-host", NKey: "UBERXOSHFHFLL7YEXXH7RYEJLK455TF4BOZLIHD5R6NF5FFISNHEXIZO", ListenerMachineID: pulumi.StringRef("fixture-host-machine")},
					{Name: "fixture-hooks", NKey: "UCYF4CJJNU55NFRALQXGPOAZRM5R5JBXI6OAZB2BHWJ4QTTB5XHFENDG", ListenerMachineID: pulumi.StringRef("fixture-hooks-machine"), GitHubWebhook: true},
					{Name: "fixture-dispatch", NKey: "UAUK2YFQ7SM5YNV4VH6NPEKN3UZVY43S4JUE5767FR4CX76R7E7JTWYJ", DispatchMachineID: pulumi.StringRef("fixture-dispatch-machine")},
					{Name: "fixture-clickhouse", NKey: "UCVLUXHFBITELHZUNIQG35K5PGQJIP6RX4LUG32L5I22JL7VGXKJQ4BV", ClickHouse: true},
					{Name: "fixture-pending", HasSeed: true},
				},
				Callout:             calloutArgs,
				ProtectedConsumers:  protectedArgs,
				StreamsOperatorMade: true,
				StaticPublishDeny:   []string{"envoy.fixture.request.paused"},
			},
			contains: []renderedField{
				{"staticPublishDeny", `"publish": {"allow": ["envoy.fixture.request.>"], "deny": ["envoy.fixture.request.private", "envoy.fixture.request.paused"]}`},
				{"users[].subscribe", `"subscribe": {"allow": ["envoy.fixture.reply.>"], "deny": ["envoy.fixture.reply.private"]}`},
				{"users[].githubWebhook", `"$JS.EVENT.ADVISORY.STREAM.CREATED.ENVOY_CI_COPIES"`},
			},
			excludes: []string{`$JS.API.STREAM.CREATE.FIXTURE`, "fixture-pending", "envoy-login-level"},
		},
		{
			name: "private-held-render",
			file: `{
				"users":[` + authUser + `,
					{"name":"fixture-daemon","nkey":"UBHS7ZOUV24G5LDHYM4H4PBRLBEYK62JIFJVBMFBRCY63D3XC45MCRKF","daemon":true}],
				"privateProjects":true,
				"privateProjectsDaemon":"fixture-daemon",
				"heldRender":true,
				"loginLevel":0,
				` + callout + `,
				` + protected + `
			}`,
			authorization: envoyaws.AuthorizationArgs{
				Users: []envoyaws.UserArgs{
					authService,
					{Name: "fixture-daemon", NKey: "UBHS7ZOUV24G5LDHYM4H4PBRLBEYK62JIFJVBMFBRCY63D3XC45MCRKF", Daemon: true},
				},
				Callout:               calloutArgs,
				PrivateProjects:       true,
				PrivateProjectsDaemon: "fixture-daemon",
				ProtectedConsumers:    protectedArgs,
				HeldRender:            true,
				LoginLevel:            pulumi.IntRef(0),
			},
			contains: []renderedField{
				{"privateProjects", `"envoy-private-projects"`},
				{"heldRender", `"_ENVOY_HELD.none"`},
				{"loginLevel", `"envoy-login-level": "0"`},
			},
		},
		{
			name: "account-layout",
			file: `{
				"users":[` + authUser + `],
				"privateProjects":true,
				"accountLayout":"first-hold",
				"accountLayoutEdgeMachines":["fixture-edge"],
				"loginLevel":1,
				"loginJudge":true,
				` + callout + `
			}`,
			authorization: envoyaws.AuthorizationArgs{
				Users:                     []envoyaws.UserArgs{authService},
				Callout:                   calloutArgs,
				PrivateProjects:           true,
				AccountLayout:             "first-hold",
				AccountLayoutEdgeMachines: []string{"fixture-edge"},
				LoginLevel:                pulumi.IntRef(1),
				LoginJudge:                true,
			},
			contains: []renderedField{
				{"accountLayout", `"envoy-layout-first-hold"`},
				{"accountLayoutEdgeMachines", `"_INBOX_envoy_edge_fixture-edge.>"`},
				{"loginLevel", `"envoy-login-level": "1"`},
				{"loginJudge", `"$SYS.REQ.USER.AUTH envoy-auth-judge"`},
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			want, stderr, code := run("nats-start-script", "--authorization-file", writeFile(t, row.file),
				"--config-header", configHeader, "--config-path", configPath, "--member-config", writeFile(t, member))
			require.Equal(t, 0, code, "standalone renderer rejected the fixture: %s", stderr)
			require.Empty(t, stderr)

			in := natsArgs()
			in.Authorization = &row.authorization
			in.ConfigHeader, in.ServerArgs, in.ConfigPath = []string{configHeader}, nil, pulumi.StringRef(configPath)
			m := registered(t, func(ctx *pulumi.Context, opts pulumi.ResourceOption) error {
				_, err := envoyaws.NewNatsService(ctx, "example-nats", in, opts)
				return err
			})
			command, ok := container(t, m, "nats")["command"].([]any)
			require.True(t, ok, "the task definition carries a command array")
			require.Len(t, command, 1)
			got, ok := command[0].(string)
			require.True(t, ok, "the task definition carries a startup script")
			for _, field := range row.contains {
				require.True(t, strings.Contains(want, field.fragment), "%s: standalone script is missing %q", field.input, field.fragment)
				require.True(t, strings.Contains(got, field.fragment), "%s: Pulumi script is missing %q", field.input, field.fragment)
			}
			for _, mark := range row.excludes {
				require.False(t, strings.Contains(want, mark), "authorization file script includes %q", mark)
				require.False(t, strings.Contains(got, mark), "Pulumi script includes %q", mark)
			}
			require.Equal(t, want, got, "Pulumi registered a different NATS startup script from the standalone renderer")
		})
	}
}

func TestTheAuthorizationFileRefusesAMalformedOrOmittedKey(t *testing.T) {
	t.Parallel()
	const callout = `"callout": {"issuer": "AB2TCXFBYSIN24KFPVJARBN5CHCL4ZCV5SBWSONTZ2WYXS3XTAEK6S3G", ` +
		`"xkey": "XBVCTZK3PV5Y7TBIVYTDZBP3O2YGHUUL7MMENN4DTZIREJCPGLTAF6EL", "serviceUser": "example-daemon"}`
	withKey := func(entry string) string { return strings.TrimSuffix(authorizationJSON, "}") + ", " + entry + "}" }
	withCallout := strings.Replace(authorizationJSON, `"noAuthUser": "example-fallback"`, callout, 1)
	inFirstUser := func(old, replacement string) string { return strings.Replace(authorizationJSON, old, replacement, 1) }
	for _, row := range []struct {
		name            string
		defect, control string
		want            string
	}{
		{
			name: "Google's permissions input on a user",
			defect: inFirstUser(`"hasSeed": true`,
				`"hasSeed": true, "permissions": {"publish": {"allow": ["envoy.example.>"]}, "subscribe": {"allow": ["_INBOX.>"]}}`),
			control: authorizationJSON,
			want:    `json: unknown field "permissions"`,
		},
		{
			name:    "a machineId on a user",
			defect:  inFirstUser(`"hasSeed": true`, `"hasSeed": true, "machineId": "example-host"`),
			control: authorizationJSON,
			want:    `json: unknown field "machineId"`,
		},
		{
			name:    "Google's authCallout input",
			defect:  strings.Replace(withCallout, `"callout"`, `"authCallout"`, 1),
			control: withCallout,
			want:    `json: unknown field "authCallout"`,
		},
		{
			name:    "a callout key in another case",
			defect:  strings.Replace(withCallout, `"serviceUser"`, `"serviceuser"`, 1),
			control: withCallout,
			want:    `callout: key "serviceuser" is spelled "serviceUser" in the schema`,
		},
		{
			name:    "a protected consumers key in another case",
			defect:  withKey(`"protectedConsumers": {"projects": ["INFRA"], "listenerMachineIDs": ["example-listener"]}`),
			control: withKey(`"protectedConsumers": {"projects": ["INFRA"], "listenerMachineIds": ["example-listener"]}`),
			want:    `protectedConsumers: key "listenerMachineIDs" is spelled "listenerMachineIds" in the schema`,
		},
		{
			name:    "a boolean given as a string",
			defect:  withKey(`"heldRender": "true"`),
			control: withKey(`"heldRender": false`),
			want:    "json: cannot unmarshal string into Go struct field",
		},
		{
			name:    "a layout step the hub does not know",
			defect:  withKey(`"accountLayout": "example-step"`),
			control: withKey(`"accountLayout": ""`),
			want:    "authorization.accountLayout: ",
		},
		{
			name:    "omitted users, where aws:Authorization takes no listener",
			defect:  `{"noAuthUser": ""}`,
			control: authorizationJSON,
			want:    "authorization: users: at least one user is required\n",
		},
		{
			name:    "an omitted allow, which nats-server reads as every subject",
			defect:  inFirstUser(`"publish": {"allow": ["envoy.example.>"], "deny"`, `"publish": {"deny"`),
			control: authorizationJSON,
			want:    "authorization: users[0]: its publish rules admit notifications.envoy.hold.barrier",
		},
		{
			name:    "an omitted callout xkey",
			defect:  strings.Replace(withCallout, `"xkey": "XBVCTZK3PV5Y7TBIVYTDZBP3O2YGHUUL7MMENN4DTZIREJCPGLTAF6EL", `, "", 1),
			control: withCallout,
			want:    "authorization: callout.xkey is required",
		},
		{
			name:    "a user for clients without a credential beside a callout",
			defect:  withKey(callout),
			control: withCallout,
			want:    "authorization: noAuthUser beside callout lets in a client that presents no credential",
		},
		{
			name:    "an omitted user name",
			defect:  inFirstUser(`"name": "example-listener",`, ""),
			control: authorizationJSON,
			want:    `authorization: users[0] "": name must match`,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			render := func(text string) (string, string, int) {
				return run("nats-start-script", "--authorization-file", writeFile(t, text), "--config-path", "/tmp/nats-server.conf")
			}
			require.NotEqual(t, row.control, row.defect, "the row changes the file it controls")
			stdout, stderr, code := render(row.control)
			require.Equal(t, 0, code, "the control renders: %s", stderr)
			require.NotEmpty(t, stdout)

			stdout, stderr, code = render(row.defect)
			require.Equal(t, 2, code, stderr)
			require.Empty(t, stdout)
			require.Contains(t, stderr, "refused: --authorization-file: "+row.want)
		})
	}
}
