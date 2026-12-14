package sandbox

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"path/filepath"
	"reflect"
	goruntime "runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/envoy/testcheckout"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/privacy"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestEveryPodKindTakesItsLogin(t *testing.T) {
	t.Parallel()
	required := loginPodInventory(t)
	for _, store := range []ompsessions.Store{postgresStore, cloudSQLWriterStore} {
		for _, login := range []privacy.Login{privacy.LoginPublic, privacy.LoginPrivate} {
			name := string(store.Kind) + "/public"
			if login == privacy.LoginPrivate {
				name = string(store.Kind) + "/private"
			}
			t.Run(name, func(t *testing.T) {
				opts := testOptions()
				opts.SessionStore = store
				opts.PrivateSessionDSNClass = "project-private-login"
				opts.Pod.ServiceAccount = "project-pod"
				opts.Pod.ControllerServiceAccount = "project-controller"
				opts.ProviderKeys = map[string]string{"PROVIDER_SETTING": "provider-setting", "ENVOY_TOKEN": "shared-envoy"}
				opts.ProvidersSecrets = []string{"NATS_NKEY_SEED"}
				opts.LaunchSecrets = []string{"NATS_NKEY_SEED"}
				reader := &placementStateReader{state: loginState(login)}
				opts.Privacy = privacy.New(testProject, reader, privacy.Options{PrivateLoginConfigured: true})
				opts.Privacy.Refresh(context.Background())
				uncovered := map[*Runtime]string{}
				configured := func(name string, opts Options) *Runtime {
					r, err := configure(opts)
					if err != nil {
						t.Fatal(err)
					}
					uncovered[r] = name
					return r
				}
				r := configured("role", opts)
				operatorOpts := opts
				operatorOpts.Pod = operatorRouteFixture(t)
				operator := configured("operator", operatorOpts)
				built := map[string]bool{}
				buildPod := func(target *Runtime, spec runtime.SpawnSpec) corev1.PodSpec {
					l := launchOf(t, target, spec)
					kind := reflect.TypeOf(l.kind)
					if kind.Kind() == reflect.Pointer {
						kind = kind.Elem()
					}
					if target == r {
						built["podKind "+kind.Name()] = true
					}
					delete(uncovered, target)
					return loginPodBuilder(built, target.podTemplate)(l).Spec
				}
				for _, row := range []struct {
					name    string
					build   func() corev1.PodSpec
					account string
					session bool
				}{
					{"role", func() corev1.PodSpec { return buildPod(r, workerSpec(t)) }, "project-pod", true},
					{"controller", func() corev1.PodSpec { return buildPod(r, controllerSpec(t)) }, "project-controller", true},
					{"probe", func() corev1.PodSpec {
						return loginPodBuilder(built, r.probeManifest)("probe", ImageProbe{login: login}, time.Time{}).Spec.PodTemplate.Spec
					}, "project-pod", true},
					{"operator", func() corev1.PodSpec { return buildPod(operator, childSpec(t)) }, "operator-account", true},
					{"cache", func() corev1.PodSpec {
						repo := workerSpec(t).Repository
						return loginPodBuilder(built, r.cachePodTemplate)(CacheSandboxName(r.project, repo), repo).Spec
					}, "project-pod", false},
				} {
					t.Run(row.name, func(t *testing.T) {
						pod := row.build()
						if pod.ServiceAccountName != row.account {
							t.Fatalf("account = %q, want %q", pod.ServiceAccountName, row.account)
						}
						private := row.session && login == privacy.LoginPrivate
						var mounted bool
						for _, volume := range pod.Volumes {
							if volume.Name == "private-session-dsn" {
								mounted = true
								if !private || volume.CSI == nil || volume.CSI.Driver != "secrets-store-gke.csi.k8s.io" || volume.CSI.ReadOnly == nil || !*volume.CSI.ReadOnly || volume.CSI.VolumeAttributes["secretProviderClass"] != "project-private-login" {
									t.Fatalf("private volume = %+v", volume)
								}
							}
							if private && volume.Name == sessionWriterTokenVolume {
								t.Fatal("private pod carries the public writer token")
							}
						}
						if mounted != private {
							t.Fatalf("private volume present = %t, want %t", mounted, private)
						}
						if !row.session && podSessionLogin(&pod) != privacy.LoginNone {
							t.Fatal("cache pod carries session-login evidence")
						}
						if private {
							if got := podSessionLogin(&pod); got != privacy.LoginPrivate {
								t.Fatalf("actual login = %v", got)
							}
							for _, item := range providersItems(pod) {
								if item.Key == store.DSNSecretKey() || item.Path == ompsessions.DSNFileName || envoyBearer(item.Path) {
									t.Fatalf("private pod projects public session key: %+v", item)
								}
							}
							for _, c := range pod.Containers {
								if env := envOf(c); env["ENVOY_TOKEN"] != "" || env["ENVOY_TOKEN_FILE"] != "" {
									t.Fatalf("private container carries a shared Envoy bearer: %+v", env)
								}
								for _, flag := range append(sessionProxyFlagNames[:], sessionProxyAccountFlag, sessionWriterAudienceFlag) {
									if slices.Contains(c.Command, flag) {
										t.Fatalf("private command carries %s", flag)
									}
								}
								mount := mountHolding(c, ompsessions.PrivateDSNFile)
								if mount == nil || mount.Name != "private-session-dsn" || !mount.ReadOnly {
									t.Fatalf("private file mount = %+v", mount)
								}
							}
						}
						if row.session {
							items := providersItems(pod)
							if !slices.Contains(items, corev1.KeyToPath{Key: "provider-setting", Path: "PROVIDER_SETTING"}) || !slices.Contains(items, corev1.KeyToPath{Key: "NATS_NKEY_SEED", Path: "NATS_NKEY_SEED"}) {
								t.Fatalf("unrelated provider projections lost: %+v", items)
							}
							if row.name == "operator" {
								c := pod.Containers[0]
								if mount := mountHolding(c, "/var/run/operator/token"); mount == nil || mount.Name != "operator-token" {
									t.Fatalf("operator model identity lost: %+v", c.VolumeMounts)
								}
							}
						}
					})
				}
				for _, kind := range required {
					if !built[kind] {
						t.Errorf("pod kind %q has no login behavioral row", kind)
					}
				}
				for _, name := range slices.Sorted(maps.Values(uncovered)) {
					t.Errorf("pod kind %q has no login behavioral row", name)
				}
				for _, spec := range []runtime.SpawnSpec{workerSpec(t), controllerSpec(t)} {
					l, err := r.prepare(spec)
					if err != nil {
						t.Fatal(err)
					}
					env := r.mainEnvironment(l)
					if login == privacy.LoginPrivate && envOf(corev1.Container{Env: env})[ompsessions.DSNFileVariable] != "/var/run/legion/private-session-dsn/OMP_SESSION_SQL_DSN" {
						t.Fatalf("private child environment = %+v", env)
					}
				}
			})
		}
	}
}

func loginPodBuilderName(build any) string {
	name := goruntime.FuncForPC(reflect.ValueOf(build).Pointer()).Name()
	return strings.TrimSuffix(strings.TrimPrefix(name, reflect.TypeFor[Runtime]().PkgPath()+"."), "-fm")
}

func loginPodBuilder[F any](built map[string]bool, build F) F {
	built["constructor "+loginPodBuilderName(build)] = true
	return build
}

// A constructor or supported kind added in production must not leave an unchanged row table green.
func loginPodInventory(t *testing.T) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(testcheckout.Dir(t), "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	required := map[string]bool{}
	selectors := map[string]bool{
		loginPodBuilderName(podKindOf):  false,
		loginPodBuilderName(podKindFor): false,
	}
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parse pod inventory %s: %v", path, err)
		}
		core := ""
		for _, imp := range file.Imports {
			if imported, err := strconv.Unquote(imp.Path.Value); err == nil && imported == "k8s.io/api/core/v1" {
				core = "v1"
				if imp.Name != nil {
					core = imp.Name.Name
				}
			}
		}
		isPodSpec := func(expr ast.Expr) bool {
			sel, ok := expr.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "PodSpec" {
				return false
			}
			pkg, ok := sel.X.(*ast.Ident)
			return ok && core != "" && pkg.Name == core
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			name := fn.Name.Name
			if fn.Recv != nil {
				receiver := fn.Recv.List[0].Type
				pointer := ""
				if star, ok := receiver.(*ast.StarExpr); ok {
					receiver, pointer = star.X, "*"
				}
				typ, ok := receiver.(*ast.Ident)
				if !ok {
					t.Fatalf("cannot inventory pod receiver at %s", fset.Position(fn.Pos()))
				}
				name = "(" + pointer + typ.Name + ")." + name
			}
			if fn.Type.Results != nil {
				for _, result := range fn.Type.Results.List {
					typ, template := result.Type.(*ast.Ident)
					if isPodSpec(result.Type) || template && typ.Name == "podTemplate" {
						required["constructor "+name] = true
					}
				}
			}
			_, selector := selectors[name]
			if selector {
				selectors[name] = true
			}
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				if literal, ok := node.(*ast.CompositeLit); ok && isPodSpec(literal.Type) {
					required["constructor "+name] = true
				}
				ret, ok := node.(*ast.ReturnStmt)
				if !selector || !ok {
					return true
				}
				if len(ret.Results) == 0 {
					t.Fatalf("cannot inventory supported pod kind at %s", fset.Position(ret.Pos()))
				}
				expr := ret.Results[0]
				if ident, ok := expr.(*ast.Ident); ok && ident.Name == "nil" {
					return true
				}
				if address, ok := expr.(*ast.UnaryExpr); ok && address.Op == token.AND {
					expr = address.X
				}
				literal, ok := expr.(*ast.CompositeLit)
				if !ok {
					t.Fatalf("cannot inventory supported pod kind at %s", fset.Position(ret.Pos()))
				}
				typ, ok := literal.Type.(*ast.Ident)
				if !ok {
					t.Fatalf("cannot inventory supported pod type at %s", fset.Position(ret.Pos()))
				}
				required["podKind "+typ.Name] = true
				return true
			})
		}
	}
	for name, found := range selectors {
		if !found {
			t.Fatalf("pod inventory found no %s selector", name)
		}
	}
	if len(required) == 0 {
		t.Fatal("pod inventory found no constructors or supported kinds")
	}
	return slices.Sorted(maps.Keys(required))
}

func loginState(login privacy.Login) dispatch.Privacy {
	if login == privacy.LoginPrivate {
		return dispatch.Privacy{State: dispatch.PrivacyPrivate}
	}
	return dispatch.Privacy{State: dispatch.PrivacyPublic}
}
