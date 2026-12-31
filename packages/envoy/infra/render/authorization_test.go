package render_test

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	envoyaws "github.com/sjawhar/envoy/infra/aws"
	"github.com/sjawhar/envoy/infra/aws/rendering"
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
			MachineID         *string  `json:"machineID"`
			ListenerMachineID *string  `json:"listenerMachineId"`
			DispatchMachineID []string `json:"dispatchMachineId"`
			Daemon            bool     `json:"daemon"`
			ClickHouse        bool     `json:"clickHouse"`
		}
		require.Equal(t, []string{
			"users.seeded: an embedded field, whose keys encoding/json promotes",
			"users.dispatchMachineId: string in the schema, []string in the file",
			"users.githubWebhook: in the schema, not in the file",
			"users.hasSeed: in the schema, not in the file",
			"users.machineId: in the schema, not in the file",
			"users.publish.deny: in the schema, not in the file",
			"users.subscribe.deny: in the schema, not in the file",
			"users.machineID: in the file, not in the schema",
		}, keyDifferences("users.", reflect.TypeFor[envoyaws.UserArgs](), reflect.TypeFor[user]()))
	})
}

func TestTheAuthorizationFileRefusesAMalformedOrOmittedKey(t *testing.T) {
	t.Parallel()
	const callout = `"callout": {"issuer": "AB2TCXFBYSIN24KFPVJARBN5CHCL4ZCV5SBWSONTZ2WYXS3XTAEK6S3G", ` +
		`"xkey": "XBVCTZK3PV5Y7TBIVYTDZBP3O2YGHUUL7MMENN4DTZIREJCPGLTAF6EL", "serviceUser": "example-daemon"}`
	withKey := func(entry string) string { return strings.TrimSuffix(authorizationJSON, "}") + ", " + entry + "}" }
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
			name:    "Google's authCallout input",
			defect:  withKey(strings.Replace(callout, `"callout"`, `"authCallout"`, 1)),
			control: withKey(callout),
			want:    `json: unknown field "authCallout"`,
		},
		{
			name:    "a callout key in another case",
			defect:  withKey(strings.Replace(callout, `"serviceUser"`, `"serviceuser"`, 1)),
			control: withKey(callout),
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
			defect:  withKey(strings.Replace(callout, `"xkey": "XBVCTZK3PV5Y7TBIVYTDZBP3O2YGHUUL7MMENN4DTZIREJCPGLTAF6EL", `, "", 1)),
			control: withKey(callout),
			want:    "authorization: callout.xkey is required",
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
