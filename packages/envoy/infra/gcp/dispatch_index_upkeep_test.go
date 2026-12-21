package gcp_test

import (
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/internal/dispatch/indexupkeep/namedtables"
)

// ownConnectionName is the connection name the test mocks give the component's own Cloud SQL
// instance (newMocks).
const ownConnectionName = "example-project:us-central1:example-dispatch"

// databaseGauge true renders DISPATCH_DATABASE_GAUGE on the app's container, in every mode that
// runs the app: the connection name of the Cloud SQL instance the app pod's cloud-sql-proxy
// sidecar connects to, the component's own instance's or the one existingDatabaseInstance names,
// which is the instance whose disk and CPU the server's rebuild guards judge. Unset or false, no
// variable renders. It renders right before DISPATCH_LISTEN_HOST, and the input changes no other
// object: the declaration and every registration but the app's Deployment carry what the same
// arguments carry without it, and that Deployment differs by the one variable alone.
//
// Control: render the variable from a fixed name, and the existingDatabaseInstance row fails;
// render it while false, and the false rows fail; render it into the listener's pod too, and
// requireOnlyTheAppEnvDiffers fails on that object.
func TestDispatchRendersTheDatabaseGauge(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		args  func() *gcp.DispatchArgs
		gauge *bool
		want  string
	}{
		{"true beside the front door", dispatchArgs, pulumi.BoolRef(true), ownConnectionName},
		{"true beside publicOrigin", dispatchPublicOriginArgs, pulumi.BoolRef(true), ownConnectionName},
		{"true behind the IAP door", dispatchIAPArgs, pulumi.BoolRef(true), ownConnectionName},
		{"true in the sandbox", dispatchSandboxArgs, pulumi.BoolRef(true), ownConnectionName},
		{"true on an instance the component does not make", existingDatabaseInstanceArgs, pulumi.BoolRef(true), replicaConnectionName},
		{"false beside the front door", dispatchArgs, pulumi.BoolRef(false), ""},
		{"false in the sandbox", dispatchSandboxArgs, pulumi.BoolRef(false), ""},
		{"unset beside the front door", dispatchArgs, nil, ""},
		{"unset on an instance the component does not make", existingDatabaseInstanceArgs, nil, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := row.args()
			args.DatabaseGauge = row.gauge
			m, err := runDispatch(t, args, true)
			require.NoError(t, err)
			base, err := runDispatch(t, row.args(), true)
			require.NoError(t, err)
			requireOnlyTheAppEnvDiffers(t, base, m, "DISPATCH_DATABASE_GAUGE")
			if row.want == "" {
				require.NotContains(t, appEnv(t, m), "DISPATCH_DATABASE_GAUGE")
				return
			}
			require.Equal(t, row.want, appEnv(t, m)["DISPATCH_DATABASE_GAUGE"])
			require.Equal(t, proxyConnectionName(t, m), appEnv(t, m)["DISPATCH_DATABASE_GAUGE"],
				"the gauge reads the instance the proxy connects to")
			requireRightAfter(t, m, "DISPATCH_DATABASE_GAUGE", "DISPATCH_LISTEN_HOST")
		})
	}
}

// indexUpkeepTables renders DISPATCH_INDEX_UPKEEP_TABLES on the app's container wherever it is set,
// in every mode that runs the app: the entries comma-joined in the order given, which Dispatch's own
// reader of the setting (namedtables.Parse) takes as the same tables, right before
// DISPATCH_LISTEN_HOST and right after DISPATCH_DATABASE_GAUGE where that renders. Unset or empty,
// nothing renders. The input changes no other object.
//
// Control: join the entries with another separator, and the parse check fails; render the variable
// while the list is empty, and the empty rows fail; render it before the gauge, and the row beside
// the gauge fails.
func TestDispatchRendersTheIndexUpkeepTables(t *testing.T) {
	t.Parallel()
	tables := []string{"public.meaning_vectors_p_*", "public.embeddings"}
	const joined = "public.meaning_vectors_p_*,public.embeddings"
	withGauge := dispatchArgsWith(func(a *gcp.DispatchArgs) { a.DatabaseGauge = pulumi.BoolRef(true) })
	for _, row := range []struct {
		name string
		args func() *gcp.DispatchArgs
		set  []string
		want string
	}{
		{"set beside the front door", dispatchArgs, tables, joined},
		{"set beside publicOrigin", dispatchPublicOriginArgs, tables, joined},
		{"set behind the IAP door", dispatchIAPArgs, tables, joined},
		{"set in the sandbox", dispatchSandboxArgs, tables, joined},
		{"set beside the gauge", withGauge, tables, joined},
		{"one table", dispatchArgs, []string{"public.embeddings"}, "public.embeddings"},
		{"unset beside the front door", dispatchArgs, nil, ""},
		{"unset beside the gauge", withGauge, nil, ""},
		{"sent empty in the sandbox", dispatchSandboxArgs, []string{}, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := row.args()
			args.IndexUpkeepTables = row.set
			m, err := runDispatch(t, args, true)
			require.NoError(t, err)
			base, err := runDispatch(t, row.args(), true)
			require.NoError(t, err)
			requireOnlyTheAppEnvDiffers(t, base, m, "DISPATCH_INDEX_UPKEEP_TABLES")
			if row.want == "" {
				require.NotContains(t, appEnv(t, m), "DISPATCH_INDEX_UPKEEP_TABLES")
				return
			}
			rendered := appEnv(t, m)["DISPATCH_INDEX_UPKEEP_TABLES"]
			require.Equal(t, row.want, rendered)
			var want []namedtables.Match
			for _, entry := range row.set {
				match, err := namedtables.Parse(entry)
				require.NoError(t, err)
				want = append(want, match...)
			}
			got, err := namedtables.Parse(rendered.(string))
			require.NoError(t, err, "Dispatch takes the rendered setting")
			require.Equal(t, want, got, "Dispatch reads the tables the entries name")
			requireRightAfter(t, m, "DISPATCH_INDEX_UPKEEP_TABLES", "DISPATCH_LISTEN_HOST")
			if row.args().DatabaseGauge != nil {
				requireRightAfter(t, m, "DISPATCH_DATABASE_GAUGE", "DISPATCH_INDEX_UPKEEP_TABLES")
			}
		})
	}
}

// indexUpkeepTables is refused by its own name, as a core.InputError naming it, before anything
// registers, on each entry Dispatch's reader of the setting refuses at boot (namedtables.Parse),
// with that reader's reason: a * that is not an entry's last character, an entry with no schema,
// and a prefix that names every table of its schema. An empty or blank entry, which would render
// an empty entry into the joined setting, is refused too. The refusal names the entry by its
// index. A seed in an entry is refused as in every plain input
// (TestDispatchRefusesAnNKeySeedInAPlainInput), and clusterOnly refuses the input as it refuses
// every input that configures Dispatch (TestDispatchClusterOnlyRefusesEveryDispatchInput).
//
// Control: drop the per-entry check, and every row registers Dispatch and fails.
func TestDispatchRefusesIndexUpkeepTablesDispatchWouldRefuse(t *testing.T) {
	t.Parallel()
	with := func(base func() *gcp.DispatchArgs, tables ...string) func() *gcp.DispatchArgs {
		return editedDispatchArgs(base, func(a *gcp.DispatchArgs) { a.IndexUpkeepTables = tables })
	}
	const write = "write <schema>.<table> or <schema>.<prefix>*"
	for _, row := range []struct {
		name string
		args func() *gcp.DispatchArgs
		want string
	}{
		{"a * in the middle", with(dispatchArgs, "public.meaning_*_vectors"),
			`indexUpkeepTables[0] "public.meaning_*_vectors": the index upkeep's table "public.meaning_*_vectors" holds a * that is not its last character`},
		{"a * in the middle after a good entry, in the sandbox", with(dispatchSandboxArgs, "public.embeddings", "public.a*b"),
			`indexUpkeepTables[1] "public.a*b": the index upkeep's table "public.a*b" holds a * that is not its last character`},
		{"no schema", with(dispatchArgs, "embeddings"),
			`indexUpkeepTables[0] "embeddings": the index upkeep's table "embeddings" names no schema: ` + write},
		{"a prefix that names every table of its schema", with(dispatchArgs, "public.*"),
			`indexUpkeepTables[0] "public.*": the index upkeep's table "public.*" names no table or prefix after its schema`},
		{"an empty entry", with(dispatchArgs, ""),
			`indexUpkeepTables[0] "" names no table: ` + write},
		{"a blank entry after a good one", with(dispatchArgs, "public.embeddings", "  "),
			`indexUpkeepTables[1] "  " names no table: ` + write},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, err := gcp.ResolveDispatch(row.args())
			require.EqualError(t, err, row.want)
			requireInputError(t, err, "indexUpkeepTables")
			m, err := runDispatch(t, row.args(), true)
			require.ErrorContains(t, err, "envoy-infra:gcp:Dispatch example-dispatch: "+row.want)
			require.NotContains(t, m.Types(), deploymentType, "nothing of Dispatch's registers")
		})
	}
}

// The two inputs reach the pod over the wire a consumer's SDK sends them on, through the plugin's
// own Construct, in a preview, which is how a deployment's stack first meets them: a plain boolean
// and a plain list of strings, decoded and rendered as the direct path renders them.
//
// Control: render neither variable (dispatch_kube.go as the inputs' first commit has it), and this
// test fails on the missing gauge.
func TestConstructRendersTheIndexUpkeepInputsInAPreview(t *testing.T) {
	t.Parallel()
	inputs := dispatchConstructBaseInputs()
	inputs["databaseGauge"] = property.New(true)
	inputs["indexUpkeepTables"] = stringArray("public.meaning_vectors_p_*", "public.embeddings")
	m, _, err := constructDispatch(t, inputs, true)
	require.NoError(t, err)
	env := appEnv(t, m)
	require.Equal(t, ownConnectionName, env["DISPATCH_DATABASE_GAUGE"])
	require.Equal(t, "public.meaning_vectors_p_*,public.embeddings", env["DISPATCH_INDEX_UPKEEP_TABLES"])
	requireRightAfter(t, m, "DISPATCH_DATABASE_GAUGE", "DISPATCH_INDEX_UPKEEP_TABLES")
	requireRightAfter(t, m, "DISPATCH_INDEX_UPKEEP_TABLES", "DISPATCH_LISTEN_HOST")
}
