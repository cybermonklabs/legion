package gcp_test

import (
	"fmt"
	"go/ast"
	"go/parser"
	gotoken "go/token"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
)

// dispatchServerSettingNames reads only the rows each feature declares through declareSettingGroup,
// not other constants or strings in the source that could mention a variable which no setting reads.
// A row names its variable with a string literal or with a string constant that one of the same
// settings_*.go files declares, the only Go files of cmd/dispatch in this test's Bazel data.
func dispatchServerSettingNames(t *testing.T, files []*ast.File) map[string]bool {
	t.Helper()
	return dispatchSettingRowNames(t, files, dispatchSettingConstants(t, files))
}

func dispatchSettingsSources(t *testing.T) []*ast.File {
	t.Helper()
	paths, err := filepath.Glob("../../cmd/dispatch/settings_*.go")
	require.NoError(t, err)
	require.NotEmpty(t, paths)
	var files []*ast.File
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(gotoken.NewFileSet(), path, nil, parser.SkipObjectResolution)
		require.NoError(t, err)
		files = append(files, f)
	}
	return files
}

// dispatchSettingConstants is every string constant the files declare with a literal value.
func dispatchSettingConstants(t *testing.T, files []*ast.File) map[string]string {
	t.Helper()
	constants := map[string]string{}
	for _, f := range files {
		for _, declaration := range f.Decls {
			constDecl, ok := declaration.(*ast.GenDecl)
			if !ok || constDecl.Tok != gotoken.CONST {
				continue
			}
			for _, spec := range constDecl.Specs {
				decl := spec.(*ast.ValueSpec)
				for i, name := range decl.Names {
					if i >= len(decl.Values) {
						continue
					}
					if literal, ok := decl.Values[i].(*ast.BasicLit); ok && literal.Kind == gotoken.STRING {
						value, err := strconv.Unquote(literal.Value)
						require.NoError(t, err)
						constants[name.Name] = value
					}
				}
			}
		}
	}
	return constants
}

// dispatchSettingRowNames is the variable of each row the files declare, with its _FILE form for a
// row that has one.
func dispatchSettingRowNames(t *testing.T, files []*ast.File, constants map[string]string) map[string]bool {
	t.Helper()
	names := map[string]bool{}
	for _, f := range files {
		for _, declaration := range f.Decls {
			groupDecl, ok := declaration.(*ast.GenDecl)
			if !ok || groupDecl.Tok != gotoken.VAR {
				continue
			}
			for _, spec := range groupDecl.Specs {
				rows := declaredSettingRows(t, spec.(*ast.ValueSpec))
				if rows == nil {
					continue
				}
				for _, element := range rows.Elts {
					name, file := settingRowVariable(t, element.(*ast.CompositeLit), constants)
					names[name] = true
					if file {
						names[name+"_FILE"] = true
					}
				}
			}
		}
	}
	require.NotEmpty(t, names, "the settings table was read")
	return names
}

// declaredSettingRows is the Settings slice of a var declared by declareSettingGroup, or nil for any
// other var.
func declaredSettingRows(t *testing.T, decl *ast.ValueSpec) *ast.CompositeLit {
	t.Helper()
	if len(decl.Values) == 0 {
		return nil
	}
	call, ok := decl.Values[0].(*ast.CallExpr)
	if !ok {
		return nil
	}
	if function, ok := call.Fun.(*ast.Ident); !ok || function.Name != "declareSettingGroup" {
		return nil
	}
	require.Len(t, decl.Values, 1)
	require.Len(t, call.Args, 1)
	group := call.Args[0].(*ast.CompositeLit)
	require.Equal(t, "settingGroup", group.Type.(*ast.Ident).Name)
	var rows *ast.CompositeLit
	for _, field := range group.Elts {
		kv := field.(*ast.KeyValueExpr)
		if kv.Key.(*ast.Ident).Name == "Settings" {
			rows = kv.Value.(*ast.CompositeLit)
		}
	}
	require.NotNil(t, rows, "each declared setting group has a settings slice")
	require.Equal(t, "setting", rows.Type.(*ast.ArrayType).Elt.(*ast.Ident).Name)
	return rows
}

func settingRowVariable(t *testing.T, row *ast.CompositeLit, constants map[string]string) (name string, file bool) {
	t.Helper()
	var err error
	for _, field := range row.Elts {
		kv := field.(*ast.KeyValueExpr)
		switch kv.Key.(*ast.Ident).Name {
		case "Name":
			switch value := kv.Value.(type) {
			case *ast.BasicLit:
				name, err = strconv.Unquote(value.Value)
				require.NoError(t, err)
			case *ast.Ident:
				var declared bool
				name, declared = constants[value.Name]
				require.True(t, declared, "a settings row names its variable through %s, which no cmd/dispatch/settings_*.go file declares as a string constant: declare it beside its row, or write the name", value.Name)
			default:
				require.Failf(t, "a settings row names its variable in a form this inventory cannot read",
					"%T: write the name, or a string constant that a cmd/dispatch/settings_*.go file declares", kv.Value)
			}
		case "File":
			file, err = strconv.ParseBool(kv.Value.(*ast.Ident).Name)
			require.NoError(t, err)
		}
	}
	require.NotEmpty(t, name, "each server settings row names its variable")
	return name, file
}

func TestEveryDispatchVariableThePodRendersIsAServerSetting(t *testing.T) {
	t.Parallel()
	names := dispatchServerSettingNames(t, dispatchSettingsSources(t))
	for _, row := range []struct {
		name string
		args func() *gcp.DispatchArgs
		// renders is what the row's inputs must render, so that the row reaches its branch.
		renders []string
	}{
		{"defaults", dispatchArgs, nil},
		{"broker and App", func() *gcp.DispatchArgs { return dispatchBrokerAndAppArgs(t) }, nil},
		{"verdict App", func() *gcp.DispatchArgs { return dispatchVerdictAppArgs(t) }, nil},
		{"GitHub link", dispatchArgsWith(setGitHubLink), nil},
		{"Azure key", dispatchArgsWith(setAzureKey), nil},
		{"Azure federation", dispatchArgsWith(setAzureFederation), nil},
		{"public origin", dispatchPublicOriginArgs, nil},
		{"IAP", dispatchIAPArgs, nil},
		{"service identity", dispatchServiceIdentityArgs, nil},
		{"event store", dispatchArgsWith(setEventStore), nil},
		{"tailnet identity", dispatchArgsWith(func(a *gcp.DispatchArgs) { useDispatchTailnetIdentity(a) }), nil},
		{"settings without pod goldens", dispatchArgsWith(func(a *gcp.DispatchArgs) {
			a.ServedOrigins = []string{dispatchServedOrigin}
			a.FormerOrigins = []string{dispatchFormerOrigin}
			a.TrustedProxyRanges = []string{"192.0.2.0/24"}
			a.ConversationFrameOrigins = []string{"https://evals.example"}
			a.ParentStatusRuleProjects = []string{"ACME"}
			a.ProjectOwnerFallback = "owner@example.com"
			a.PprofPort = pulumi.IntRef(6060)
			a.ApiV1End = dispatchAPIV1End
			a.MergeWindowImage = dispatchMergeWindowImage
			setMergeGroupCancel(a)
			a.SignInWorkspaceDomains = dispatchWorkspaceDomains
		}), nil},
		{"issue-create scope", dispatchArgsWith(func(a *gcp.DispatchArgs) {
			a.IssueCreateScope = true
			a.IssueCreateOutageProjects = []string{"LEGION", "ACME"}
		}), []string{"DISPATCH_ISSUE_CREATE_SCOPE", "DISPATCH_ISSUE_CREATE_OUTAGE_PROJECTS"}},
		{"merge window lists", dispatchArgsWith(func(a *gcp.DispatchArgs) {
			a.MergeWindowImage = dispatchMergeWindowImage
			a.MergeWindowRepos = []string{"owner-a/repo-a"}
			a.MergeWindowQueueCaps = map[string]int{"owner-a/repo-a": 6}
			a.MergeBotModes = map[string]string{"owner-a/repo-a": "print"}
			a.MergeBotGroupSizes = map[string]int{"owner-a/repo-a": 4}
			a.MergeBotStacks = []string{"owner-a/repo-a"}
			a.MergeWindowCIGateRepos = []string{"owner-a/repo-a"}
		}), []string{
			"DISPATCH_MERGE_WINDOW_REPOS", "DISPATCH_MERGE_WINDOW_QUEUE_CAPS", "DISPATCH_MERGE_BOT_MODES",
			"DISPATCH_MERGE_BOT_GROUP_SIZES", "DISPATCH_MERGE_BOT_STACKS", "DISPATCH_MERGE_WINDOW_CI_GATE",
		}},
		{"merge bot broker", dispatchArgsWith(func(a *gcp.DispatchArgs) {
			a.BrokerUrl, a.BrokerProxyUrl, a.BrokerCaConfigMap = dispatchBrokerURL, dispatchBrokerProxyURL, dispatchBrokerConfigMap
		}), []string{"DISPATCH_BROKER_URL", "DISPATCH_BROKER_PROXY_URL", "DISPATCH_BROKER_CA_FILE"}},
		{"session-move consumers", dispatchArgsWith(func(a *gcp.DispatchArgs) {
			a.OidcAudience, a.OidcIssuer = dispatchOidcAudience, "other="+dispatchOidcIssuer+",own="+azureIssuer
			a.SessionMoveConsumers = []string{"system:serviceaccount:watch:agent-session-watch=other"}
		}), []string{"DISPATCH_SESSION_MOVE_CONSUMERS"}},
		{"Legion state tokens", dispatchArgsWith(func(a *gcp.DispatchArgs) {
			a.LegionStateTokens = []gcp.DispatchLegionStateTokenArgs{legionStateToken("LEGION", "http://legion-legion.legion.svc:13370")}
		}), []string{"DISPATCH_LEGION_STATE_TOKEN_DIR", "DISPATCH_LEGION_STATE_TOKEN_URLS"}},
		{"connection budget", func() *gcp.DispatchArgs {
			// roles.server holds the roll's five pods and the migrate Job, so both step rows take it.
			return rollWithMigrateJobBudgetArgs(6 * perPod)
		}, []string{"DISPATCH_CONNECTION_BUDGET", "DISPATCH_CONNECTION_PROCESSES"}},
	} {
		for _, step := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/step=%t", row.name, step), func(t *testing.T) {
				t.Parallel()
				args := row.args()
				args.MigrateStep = step
				m, err := runDispatch(t, args, true)
				require.NoError(t, err)
				rendered := renderedDispatchVariables(m)
				require.NotEmpty(t, rendered, "the inventory found Dispatch settings in pods")
				for name, where := range rendered {
					require.Contains(t, names, name, "%s renders a variable cmd/dispatch's settings table does not list", where)
				}
				for _, name := range row.renders {
					require.Contains(t, rendered, name, "the row's inputs render %s", name)
				}
				if step {
					m.One(t, dispatchMigrateJobType)
				} else {
					require.NotContains(t, m.Types(), dispatchMigrateJobType)
				}
			})
		}
	}
}

// The legacy chat branch serves an older Dispatch image, which reads the answerer's variables that
// the server now lists as retired, so each name it renders is a setting or a retired setting.
func TestTheLegacyChatBranchRendersOnlyServerSettingsOrRetiredOnes(t *testing.T) {
	t.Parallel()
	files := dispatchSettingsSources(t)
	known := dispatchServerSettingNames(t, files)
	for name := range dispatchRetiredSettingNames(t, files) {
		known[name] = true
	}
	for _, row := range []struct {
		name    string
		edit    func(*gcp.DispatchArgs)
		renders []string
	}{
		{"Azure answerer", func(a *gcp.DispatchArgs) {
			setAzureSignIn(a)
			a.AzureChatEndpoint = pulumi.String("https://example.services.ai.azure.com/models")
			a.AzureChatDeployment = pulumi.String("example-chat")
			a.AzureChatTokensPerMinute = pulumi.IntRef(120000)
			a.AzureChatApiVersion = pulumi.StringRef("2024-05-01-preview")
			a.AzureChatScope = pulumi.StringRef("https://cognitiveservices.azure.com/.default")
		}, []string{
			"DISPATCH_ANSWERER", "DISPATCH_AZURE_CHAT_ENDPOINT", "DISPATCH_AZURE_CHAT_DEPLOYMENT",
			"DISPATCH_AZURE_CHAT_TOKENS_PER_MINUTE", "DISPATCH_AZURE_CHAT_API_VERSION", "DISPATCH_AZURE_CHAT_SCOPE",
		}},
		{"endpoint answerer", func(a *gcp.DispatchArgs) {
			a.ChatEndpoint = pulumi.String("https://example.invalid/v1")
			a.ChatModel = pulumi.StringRef("example-chat-model")
			a.ChatTokenSecret = pulumi.String("projects/example-project/secrets/dispatch-chat")
		}, []string{"DISPATCH_ANSWERER", "DISPATCH_CHAT_ENDPOINT", "DISPATCH_CHAT_MODEL", "DISPATCH_CHAT_TOKEN_FILE"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			args := dispatchArgs()
			row.edit(args)
			m, err := runDispatch(t, args, true)
			require.NoError(t, err)
			rendered := renderedDispatchVariables(m)
			for name, where := range rendered {
				require.Contains(t, known, name, "%s renders a variable that is neither a setting nor a retired setting of cmd/dispatch", where)
			}
			for _, name := range row.renders {
				require.Contains(t, rendered, name, "the row's inputs render %s", name)
			}
		})
	}
}

// dispatchRetiredSettingNames is each name of retiredSettings, which a settings_*.go file declares:
// the variables a current server ignores with a warning. Its rows give Name by key or in the
// struct's field order.
func dispatchRetiredSettingNames(t *testing.T, files []*ast.File) map[string]bool {
	t.Helper()
	var list *ast.CompositeLit
	for _, f := range files {
		for _, declaration := range f.Decls {
			varDecl, ok := declaration.(*ast.GenDecl)
			if !ok || varDecl.Tok != gotoken.VAR {
				continue
			}
			for _, spec := range varDecl.Specs {
				decl := spec.(*ast.ValueSpec)
				if len(decl.Names) != 1 || decl.Names[0].Name != "retiredSettings" {
					continue
				}
				require.Nil(t, list, "retiredSettings is declared once")
				require.Len(t, decl.Values, 1)
				var ok bool
				list, ok = decl.Values[0].(*ast.CompositeLit)
				require.True(t, ok, "retiredSettings is a composite literal, which this census reads")
			}
		}
	}
	require.NotNil(t, list, "a cmd/dispatch/settings_*.go file declares retiredSettings")
	slice, ok := list.Type.(*ast.ArrayType)
	require.True(t, ok, "retiredSettings is a slice literal, which this census reads, not %T", list.Type)
	row, ok := slice.Elt.(*ast.StructType)
	require.True(t, ok, "retiredSettings is a slice of an inline struct, whose Name field this census reads, not %T", slice.Elt)
	position := -1
	index := 0
	for _, field := range row.Fields.List {
		for _, name := range field.Names {
			if name.Name == "Name" {
				position = index
			}
			index++
		}
	}
	require.GreaterOrEqual(t, position, 0, "retiredSettings' struct has a Name field")
	names := map[string]bool{}
	for _, element := range list.Elts {
		var value ast.Expr
		entry, ok := element.(*ast.CompositeLit)
		require.True(t, ok, "a retiredSettings row is a composite literal, which this census reads, not %T", element)
		for i, field := range entry.Elts {
			switch field := field.(type) {
			case *ast.KeyValueExpr:
				if key, ok := field.Key.(*ast.Ident); ok && key.Name == "Name" {
					value = field.Value
				}
			default:
				if i == position {
					value = field
				}
			}
		}
		literal, ok := value.(*ast.BasicLit)
		require.True(t, ok && literal.Kind == gotoken.STRING, "a retiredSettings row gives its Name as a string literal, which this census reads, not %T", value)
		name, err := strconv.Unquote(literal.Value)
		require.NoError(t, err)
		names[name] = true
	}
	require.NotEmpty(t, names, "retiredSettings was read")
	return names
}

// renderedDispatchVariables is each DISPATCH_ variable a container of the app's Deployments or its
// migrate Job renders, with the resource and container that render it.
func renderedDispatchVariables(m *pulumitest.Mocks) map[string]string {
	rendered := map[string]string{}
	for _, r := range m.Registrations() {
		if r.Type != deploymentType && r.Type != dispatchMigrateJobType {
			continue
		}
		pod := renderedPodTemplate(r)["spec"].(map[string]any)
		for _, group := range []string{"containers", "initContainers"} {
			containers, _ := pod[group].([]any)
			for _, item := range containers {
				container := item.(map[string]any)
				env, _ := container["env"].([]any)
				for _, value := range env {
					if name := value.(map[string]any)["name"].(string); strings.HasPrefix(name, "DISPATCH_") {
						rendered[name] = fmt.Sprintf("%s/%s", r.Name, container["name"])
					}
				}
			}
		}
	}
	return rendered
}
