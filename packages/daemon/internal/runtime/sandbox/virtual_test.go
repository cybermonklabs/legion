package sandbox

import (
	"bytes"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/rolestart"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
)

const (
	goldenMetadataDenialLabel = "example.com/metadata"
	testVirtualGitCache       = "https://git-cache.example.test"
)

func testVirtual() *Virtual {
	return &Virtual{Issues: []string{testTree}, DiskSize: resource.MustParse("64Gi"), GitCache: testVirtualGitCache, MetadataDenialLabel: goldenMetadataDenialLabel}
}

func virtualSandbox(v *Virtual) SandboxConfig {
	return SandboxConfig{Type: SandboxMicroVM, MicroVM: testMicroVM(), Virtual: v}
}

func TestVirtualAndCheckoutDisksInOneProject(t *testing.T) {
	t.Parallel()
	v := testVirtual()
	v.Issues = []string{"LEGION-209"}
	r := sandboxRuntime(t, SandboxConfig{Type: SandboxMicroVM, MicroVM: keptMicroVM(), Virtual: v})
	checkGolden(t, "root-microvm-kept", manifestOf(t, r, rootSpec(t)))

	l := launchOf(t, r, childSpec(t))
	s := r.sandboxManifest(l)
	if len(s.Spec.VolumeClaimTemplates) != 0 {
		t.Errorf("virtual Sandbox owns %+v, want no claim template", s.Spec.VolumeClaimTemplates)
	}
	pod := s.Spec.PodTemplate
	if pod.Metadata.Labels[labelWorkspace] != workspaceVirtual {
		t.Fatal("child pod is not virtual")
	}
	podDisk(t, pod.Spec)
	i := slices.IndexFunc(pod.Spec.Volumes, func(v corev1.Volume) bool { return v.Name == "vws-disk" })
	if i < 0 || pod.Spec.Volumes[i].Ephemeral == nil || pod.Spec.Volumes[i].PersistentVolumeClaim != nil {
		t.Fatal("the virtual workspace's block device is not an ephemeral pod volume")
	}
	withoutKeep := sandboxRuntime(t, virtualSandbox(v))
	want := withoutKeep.sandboxManifest(launchOf(t, withoutKeep, childSpec(t))).Spec.PodTemplate.Metadata.Annotations[podShapeAnnotation]
	if got := pod.Metadata.Annotations[podShapeAnnotation]; got != want {
		t.Errorf("virtual pod recorded a different shape under keep_volume: got %s, want %s", got, want)
	}
	object, err := encodeSandbox(s)
	if err != nil {
		t.Fatal(err)
	}
	disks := goldenOptions().IssueDisks()
	disks.Sandbox = r.sandboxConfig
	if refused, replacement := treeVolumeLayout(*object, issuePod{}, testProject, disks); refused != "" || replacement != "" {
		t.Errorf("the census says the virtual Sandbox is refused (%q) or needs replacement (%q)", refused, replacement)
	}
}

const virtualWorkspace = "/vws/workspaces/sjawhar/legion-smoke/legion-208"

func TestVirtualPodShape(t *testing.T) {
	t.Parallel()
	r := sandboxRuntime(t, virtualSandbox(testVirtual()))
	checkGolden(t, "root-microvm-virtual", manifestOf(t, r, rootSpec(t)))

	l := launchOf(t, r, rootSpec(t))
	template := r.podTemplate(l)
	if got := template.Metadata.Labels[labelWorkspace]; got != "virtual" {
		t.Errorf("the template's %s label = %q, want virtual", labelWorkspace, got)
	}
	pod := template.Spec
	if template.Metadata.Labels["legion.dev/sandbox"] != "microvm" || template.Metadata.Labels[goldenMetadataDenialLabel] != "denied" {
		t.Errorf("virtual pod labels = %v, want microvm and metadata denied", template.Metadata.Labels)
	}
	if got, present := template.Metadata.Annotations["io.katacontainers.config.hypervisor.kernel_params"]; present {
		t.Errorf("the virtual pod asks Kata for the guest kernel parameters %q, want none", got)
	}
	if pod.SecurityContext == nil || pod.SecurityContext.SeccompProfile == nil || pod.SecurityContext.SeccompProfile.Type != corev1.SeccompProfileTypeRuntimeDefault {
		t.Errorf("virtual pod security context = %+v, want RuntimeDefault seccomp", pod.SecurityContext)
	}
	for _, container := range append(slices.Clone(pod.InitContainers), pod.Containers...) {
		if container.SecurityContext != nil && container.SecurityContext.SeccompProfile != nil && container.SecurityContext.SeccompProfile.Type == corev1.SeccompProfileTypeUnconfined {
			t.Errorf("container %s disables seccomp", container.Name)
		}
	}
	if len(pod.InitContainers) != 2 || pod.InitContainers[0].Name != "vws" || pod.InitContainers[1].Name != initContainer {
		t.Fatalf("the init containers are %v, want vws then %s", containerNames(pod.InitContainers), initContainer)
	}
	vws := pod.InitContainers[0]
	wantCommand := []string{"/opt/lattice/bin/vwsd", "pod", "--device", "/dev/vws-disk", "--run", "/vws/run", "--owner", "1000:1000",
		"--git-cache", "https://git-cache.example.test", "--git-cache-ca-file", "/etc/git-cache/ca.crt",
		"--git-token-file", ProvisionDir + "/LEGION_PROVISION_TOKEN", "--repo", "sjawhar/legion-smoke"}
	if !slices.Equal(vws.Command, wantCommand) {
		t.Errorf("vws runs %q, want %q", vws.Command, wantCommand)
	}
	if vws.Image != r.image {
		t.Errorf("vws runs the image %s, want the issue image %s", vws.Image, r.image)
	}
	if vws.RestartPolicy == nil || *vws.RestartPolicy != corev1.ContainerRestartPolicyAlways {
		t.Errorf("vws's restartPolicy = %v, want Always, a native sidecar", vws.RestartPolicy)
	}
	if sc := vws.SecurityContext; sc == nil || sc.Privileged == nil || !*sc.Privileged || sc.RunAsUser == nil || *sc.RunAsUser != 0 ||
		sc.RunAsNonRoot == nil || *sc.RunAsNonRoot {
		t.Errorf("vws's securityContext = %+v, want privileged, user 0, runAsNonRoot false", vws.SecurityContext)
	}
	if probe := vws.StartupProbe; probe == nil || probe.Exec == nil ||
		!slices.Equal(probe.Exec.Command, []string{"/opt/lattice/bin/vwsd", "status", "--run", "/vws/run"}) {
		t.Errorf("vws's startupProbe = %+v, want exec vwsd status --run /vws/run", vws.StartupProbe)
	}
	if want := []corev1.VolumeDevice{{Name: "vws-disk", DevicePath: "/dev/vws-disk"}}; !slices.Equal(vws.VolumeDevices, want) {
		t.Errorf("vws's volumeDevices = %+v, want %+v", vws.VolumeDevices, want)
	}
	expectMount(t, vws, "vws", "/vws", corev1.MountPropagationBidirectional, false)
	expectMount(t, vws, provisionVolume, ProvisionDir, "", true)
	expectMount(t, vws, "git-cache-ca", "/etc/git-cache", "", true)

	init := pod.InitContainers[1]
	if !slices.Contains(init.Command, "--virtual") || slices.Contains(init.Command, "--listing") {
		t.Errorf("workspace-init runs %q, want --virtual and no --listing for the whole listing", init.Command)
	}
	expectMount(t, init, "vws", "/vws", corev1.MountPropagationHostToContainer, false)
	initEnv := map[string]string{}
	for _, e := range init.Env {
		initEnv[e.Name] = e.Value
	}
	if got := initEnv[workspace.GitCacheURLVariable]; got != "https://git-cache.example.test/sjawhar/legion-smoke" {
		t.Errorf("workspace-init is told %s %q, want the repository's address on the git cache", workspace.GitCacheURLVariable, got)
	}
	if got := initEnv[workspace.GitCacheCAFileVariable]; got != ProvisionDir+"/LEGION_GIT_CACHE_CA" {
		t.Errorf("workspace-init is told %s %q, want the provisioning Secret's git cache CA", workspace.GitCacheCAFileVariable, got)
	}
	for _, name := range []string{"LEGION_REPOSITORY_CACHE_URL", "LEGION_REPOSITORY_CACHE_TOKEN_FILE"} {
		if value, told := initEnv[name]; told {
			t.Errorf("workspace-init of a virtual pod is told %s %q, want no repository cache", name, value)
		}
	}

	roles := containerNamed(t, pod, workerContainer)
	if roles.WorkingDir != TreeRoot {
		t.Errorf("roles works in %s, want %s, outside the overlay", roles.WorkingDir, TreeRoot)
	}
	expectMount(t, roles, "vws", "/vws", corev1.MountPropagationHostToContainer, false)
	if i := slices.Index(roles.Command, "--workspace"); i < 0 || i+1 >= len(roles.Command) || roles.Command[i+1] != virtualWorkspace {
		t.Errorf("roles runs %q, want --workspace %s", roles.Command, virtualWorkspace)
	}
	if got := envOf(workerOf(t, r, rootSpec(t)))["LEGION_WORKSPACE"]; got != virtualWorkspace {
		t.Errorf("a role is told LEGION_WORKSPACE %q, want %s", got, virtualWorkspace)
	}

	volumes := map[string]corev1.VolumeSource{}
	for _, volume := range pod.Volumes {
		volumes[volume.Name] = volume.VolumeSource
	}
	provisioning, caOnly := volumes[provisionVolume].Secret, volumes["git-cache-ca"].Secret
	if provisioning == nil || !slices.Equal(provisioning.Items, []corev1.KeyToPath{{Key: "LEGION_PROVISION_TOKEN", Path: "LEGION_PROVISION_TOKEN"}, {Key: "LEGION_GIT_CACHE_CA", Path: "LEGION_GIT_CACHE_CA"}}) {
		t.Errorf("the provisioning volume is %+v, want the token and the git cache's CA and no repository cache bearer", volumes[provisionVolume])
	}
	if caOnly == nil || provisioning == nil || caOnly.SecretName != provisioning.SecretName || !slices.Equal(caOnly.Items, []corev1.KeyToPath{{Key: "LEGION_GIT_CACHE_CA", Path: "ca.crt"}}) {
		t.Errorf("the git-cache-ca volume is %+v, want the provisioning Secret's git cache CA alone at ca.crt", volumes["git-cache-ca"])
	}
	if dir := volumes["vws"].EmptyDir; dir == nil || dir.Medium != corev1.StorageMediumMemory || dir.SizeLimit == nil || dir.SizeLimit.String() != "16Mi" {
		t.Errorf("the vws volume is %+v, want an emptyDir in memory of 16Mi", volumes["vws"])
	}
	disk := volumes["vws-disk"].Ephemeral
	if disk == nil || disk.VolumeClaimTemplate == nil {
		t.Fatalf("the vws-disk volume is %+v, want an ephemeral claim", volumes["vws-disk"])
	}
	claimed := disk.VolumeClaimTemplate.Spec
	if claimed.VolumeMode == nil || *claimed.VolumeMode != corev1.PersistentVolumeBlock || claimed.StorageClassName == nil ||
		*claimed.StorageClassName != testMicroVMStorageClass || claimed.Resources.Requests.Storage().String() != "64Gi" {
		t.Errorf("the vws-disk claim is %+v, want a Block claim of 64Gi on %s", claimed, testMicroVMStorageClass)
	}

	lazy := testVirtual()
	lazy.LazyListing = true
	init = podOf(t, sandboxRuntime(t, virtualSandbox(lazy)), rootSpec(t)).InitContainers[1]
	if want := []string{"--virtual", "--listing", "lazy"}; !slices.Equal(init.Command[len(init.Command)-3:], want) {
		t.Errorf("workspace-init under a lazy listing runs %q, want it to end %q", init.Command, want)
	}

	elsewhere := testVirtual()
	elsewhere.GitCache = "https://git-cache.example:8443/mirror"
	moved := podOf(t, sandboxRuntime(t, virtualSandbox(elsewhere)), rootSpec(t))
	if i := slices.Index(moved.InitContainers[0].Command, "--git-cache"); i < 0 || moved.InitContainers[0].Command[i+1] != elsewhere.GitCache {
		t.Errorf("vws under another git cache base runs %q, want --git-cache %s", moved.InitContainers[0].Command, elsewhere.GitCache)
	}
	if got := gitCacheOf(moved); got != elsewhere.GitCache+"/sjawhar/legion-smoke" {
		t.Errorf("workspace-init under another git cache base reads %q, want %s/sjawhar/legion-smoke", got, elsewhere.GitCache)
	}
}

func TestTheVwsSidecarIsToldTheGitCacheByFourFlags(t *testing.T) {
	t.Parallel()
	for _, base := range []string{testVirtualGitCache, "https://git-cache.example:8443/mirror"} {
		v := testVirtual()
		v.GitCache = base
		pod := podOf(t, sandboxRuntime(t, virtualSandbox(v)), rootSpec(t))
		argv := pod.InitContainers[0].Command
		if len(argv) < 2 || argv[0] != VWSDBinary || argv[1] != "pod" || len(argv)%2 != 0 {
			t.Fatalf("vws runs %q, want %s pod and flag-value pairs", argv, VWSDBinary)
		}
		flags := map[string]string{}
		for i := 2; i < len(argv); i += 2 {
			if _, again := flags[argv[i]]; again || !strings.HasPrefix(argv[i], "--") {
				t.Fatalf("vws runs %q: %q is no flag named once", argv, argv[i])
			}
			flags[argv[i]] = argv[i+1]
		}
		want := map[string]string{
			"--device": "/dev/vws-disk", "--run": "/vws/run", "--owner": "1000:1000",
			"--git-cache": base, "--git-cache-ca-file": "/etc/git-cache/ca.crt",
			"--git-token-file": ProvisionDir + "/" + provisionTokenKey, "--repo": "sjawhar/legion-smoke",
		}
		if !maps.Equal(flags, want) {
			t.Errorf("vws under %s is told %v, want %v", base, flags, want)
		}
		if built, read := flags["--git-cache"]+"/"+flags["--repo"], gitCacheOf(pod); built != read {
			t.Errorf("vwsd builds %s from its flags, and workspace-init reads %s", built, read)
		}
	}
}

func TestPrepareGivesAVirtualPodTheGitCacheAlone(t *testing.T) {
	t.Parallel()
	r := sandboxRuntime(t, virtualSandbox(testVirtual()))
	virtual := launchOf(t, r, rootSpec(t))
	if virtual.gitCacheURL != testVirtualGitCache+"/sjawhar/legion-smoke" || virtual.cacheURL != "" {
		t.Errorf("a virtual pod's launch reads the git cache %q and the repository cache %q, want the git cache alone", virtual.gitCacheURL, virtual.cacheURL)
	}
	checkout := launchOf(t, sandboxRuntime(t, virtualSandbox(nil)), rootSpec(t))
	if checkout.gitCacheURL != "" || checkout.cacheURL == "" {
		t.Errorf("a checkout pod's launch reads the git cache %q and the repository cache %q, want the repository cache alone", checkout.gitCacheURL, checkout.cacheURL)
	}
	if l := launchOf(t, r, controllerSpec(t)); l.gitCacheURL != "" || l.cacheURL != "" {
		t.Errorf("the controller's launch reads the git cache %q and the repository cache %q, want neither", l.gitCacheURL, l.cacheURL)
	}
}

func TestCheckoutPodUnchanged(t *testing.T) {
	t.Parallel()
	others := testVirtual()
	others.Issues, others.Repositories = []string{"LEGION-209"}, []string{"sjawhar/other"}
	r := sandboxRuntime(t, virtualSandbox(others))
	checkGolden(t, "root-microvm", manifestOf(t, r, rootSpec(t)))
	gvisor := sandboxRuntime(t, SandboxConfig{CanaryIssues: []string{"LEGION-209"}, MicroVM: testMicroVM(), Virtual: others})
	checkGolden(t, "root", manifestOf(t, gvisor, rootSpec(t)))

	other := testVirtual()
	other.Issues, other.Repositories = nil, []string{"SJAWHAR/Legion-Smoke"}
	named := sandboxRuntime(t, virtualSandbox(other))
	want, err := os.ReadFile(filepath.Join("testdata", "golden", "root-microvm.json"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(goldenEncoding(t, manifestOf(t, named, rootSpec(t))), want) {
		t.Fatal("the pod of an issue whose repository the virtual block names equals root-microvm.json, so this test cannot tell a virtual pod from a checkout one")
	}
}

func TestVirtualWorkspaceOnlyInAMicroVM(t *testing.T) {
	t.Parallel()
	block := testVirtual()
	for name, tc := range map[string]struct {
		config SandboxConfig
		want   bool
	}{
		"a microVM project":                  {virtualSandbox(block), true},
		"a canary on a gVisor project":       {SandboxConfig{CanaryIssues: []string{testTree}, MicroVM: testMicroVM(), Virtual: block}, true},
		"a gVisor project":                   {SandboxConfig{MicroVM: testMicroVM(), Virtual: block}, false},
		"a canary moved into gVisor":         {SandboxConfig{Type: SandboxMicroVM, CanaryIssues: []string{testTree}, MicroVM: testMicroVM(), Virtual: block}, false},
		"a microVM project with no block":    {SandboxConfig{Type: SandboxMicroVM, MicroVM: testMicroVM()}, false},
		"a microVM project naming the other": {virtualSandbox(&Virtual{Issues: []string{"LEGION-209"}, DiskSize: block.DiskSize, MetadataDenialLabel: goldenMetadataDenialLabel}), false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := tc.config.VirtualWorkspace(testTree, "sjawhar/legion-smoke"); got != tc.want {
				t.Errorf("VirtualWorkspace = %t, want %t", got, tc.want)
			}
			r := sandboxRuntime(t, tc.config)
			if got := slices.ContainsFunc(podOf(t, r, rootSpec(t)).InitContainers, func(c corev1.Container) bool { return c.Name == "vws" }); got != tc.want {
				t.Errorf("the root's pod runs a vws sidecar: %t, want %t", got, tc.want)
			}
			if spec := podOf(t, r, controllerSpec(t)); len(spec.InitContainers) != 0 {
				t.Errorf("the controller's pod runs init containers %v", containerNames(spec.InitContainers))
			}
		})
	}
}

func TestOnlyCheckoutIssuePodsWaitForTheRepositoryCache(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withOptions(func(o *Options) {
		o.Sandbox = virtualSandbox(testVirtual())
	}))
	repo := rootSpec(t).Repository
	const checkout = "LEGION-209"
	if err := g.r.IssueRepositoryCacheWait(testTree, repo); err != nil {
		t.Fatalf("virtual workspace %s waits for the repository cache it does not use: %v", testTree, err)
	}
	if err := g.r.IssueRepositoryCacheWait(checkout, repo); err == nil {
		t.Fatalf("checkout workspace %s does not wait for its missing repository cache", checkout)
	}
	if err := g.r.EnsureRepositoryCache(g.ctx, repo); err != nil {
		t.Fatal(err)
	}
	cacheStored(g, repo)
	if err := g.r.IssueRepositoryCacheWait(checkout, repo); err == nil {
		t.Fatalf("checkout workspace %s does not wait for its unready repository cache", checkout)
	}
	cache := CacheSandboxName(testProject, repo)
	g.update(g.pod(cache), readyCacheSince(*g.now.Load()))
	g.eventually("a checkout workspace's cache is ready for pod replacement", func() bool {
		return g.r.IssueRepositoryCacheWait(checkout, repo) == nil
	})

	object, err := g.r.storedObject(cache)
	if err != nil || object == nil {
		t.Fatalf("read the ready cache's Sandbox: %v, %v", object, err)
	}
	suspended := object.DeepCopy()
	if err := unstructured.SetNestedField(suspended.Object, modeSuspended, "spec", "operatingMode"); err != nil {
		t.Fatal(err)
	}
	if err := g.r.sandboxes.GetStore().Update(suspended); err != nil {
		t.Fatal(err)
	}
	if err := g.r.IssueRepositoryCacheWait(checkout, repo); err == nil {
		t.Fatal("the cache's ready pod let a checkout replacement use a suspended Sandbox")
	}

	deleting := object.DeepCopy()
	at := metav1.NewTime(*g.now.Load())
	deleting.SetDeletionTimestamp(&at)
	if err := g.r.sandboxes.GetStore().Update(deleting); err != nil {
		t.Fatal(err)
	}
	if err := g.r.IssueRepositoryCacheWait(checkout, repo); err == nil {
		t.Fatal("the cache's ready pod let a checkout replacement use a deleting Sandbox")
	}
}

func TestNewRefusesAVirtualBlockWithNoDiskSize(t *testing.T) {
	t.Parallel()
	opts := goldenOptions()
	opts.Sandbox = virtualSandbox(&Virtual{Issues: []string{testTree}})
	if _, err := configure(opts); err == nil || !strings.Contains(err.Error(), "no disk size for the virtual workspaces' block devices") {
		t.Fatalf("configure = %v, want the refusal of a virtual block with no disk size", err)
	}
	opts.Sandbox = virtualSandbox(testVirtual())
	if _, err := configure(opts); err != nil {
		t.Fatalf("the control, a 64Gi disk: configure = %v", err)
	}
}

func TestVirtualRuntimeRefusesMissingMetadataDenialLabel(t *testing.T) {
	t.Parallel()
	opts := goldenOptions()
	opts.Sandbox = virtualSandbox(&Virtual{Issues: []string{testTree}, DiskSize: resource.MustParse("64Gi")})
	for _, label := range []string{"", " ", "unqualified", "legion.dev/sandbox"} {
		opts.Sandbox.Virtual.MetadataDenialLabel = label
		if _, err := configure(opts); err == nil || !strings.Contains(err.Error(), MetadataDenialLabelVariable) {
			t.Errorf("metadata denial label %q: configure = %v", label, err)
		}
	}
}

func TestVirtualPodUsesDeploymentMetadataDenialLabel(t *testing.T) {
	t.Parallel()
	v := testVirtual()
	v.MetadataDenialLabel = "example.org/metadata"
	r := sandboxRuntime(t, virtualSandbox(v))
	l := launchOf(t, r, rootSpec(t))
	s := r.sandboxManifest(l)
	if got := s.Spec.PodTemplate.Metadata.Labels["example.org/metadata"]; got != "denied" {
		t.Fatalf("deployment label = %q, want denied", got)
	}
	if _, exists := s.Spec.PodTemplate.Metadata.Labels[goldenMetadataDenialLabel]; exists {
		t.Fatal("virtual pod carries the label of another deployment")
	}
	delete(s.Spec.PodTemplate.Metadata.Labels, "example.org/metadata")
	if drift := r.shapeDrift(&s, l.shapeKey()); len(drift) == 0 {
		t.Error("previous virtual pod missing the deployment label was not marked for replacement")
	}
}

func TestAKeptPodKeepsTheWorkspaceItWasBuiltWith(t *testing.T) {
	t.Parallel()
	checkout, err := rolestart.WorkspaceDir(rootSpec(t).Repository, testTree)
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		before, after *Virtual
		keep          bool
		kept, next    string
		nextKept      bool
		limit         int
	}{
		"a checkout pod kept after the issue became virtual":                        {nil, testVirtual(), false, checkout, virtualWorkspace, false, 0},
		"a virtual pod kept after the issue left the block":                         {testVirtual(), nil, false, virtualWorkspace, checkout, false, 0},
		"a checkout survives while its issue is selected":                           {nil, testVirtual(), true, checkout, checkout, true, 0},
		"a virtual pod needs no kept volume until replacement":                      {testVirtual(), nil, true, virtualWorkspace, checkout, true, 0},
		"a checkout survives while its issue is selected, under a limit of 10":      {nil, testVirtual(), true, checkout, checkout, true, 10},
		"a virtual pod needs no kept volume until replacement, under a limit of 10": {testVirtual(), nil, true, virtualWorkspace, checkout, true, 10},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			block := func(v *Virtual) func(*Options) {
				return func(o *Options) {
					o.Sandbox = SandboxConfig{CanaryIssues: []string{testTree}, MicroVM: testMicroVM(), Virtual: v}
					o.Sandbox.MicroVM.KeepVolume = tc.keep
					if tc.limit > 0 {
						o.Sandbox.MicroVM.KeepVolumeLimit = new(tc.limit)
					}
				}
			}
			ca := gitCacheClient(map[string]string{gitCacheCAKey: string(newGitCacheCA(t))})
			g := newRig(t, []k8sruntime.Object{ca}, withOptions(block(tc.before)))
			testerLoc := g.spawn(workerSpec(t))
			before := g.sandbox(testerLoc.Sandbox.Name)
			kept := tc.keep && tc.before == nil
			since := before.CreationTimestamp.Add(time.Second)
			r2 := secondRuntime(t, g, block(tc.after))()
			reviewer := testSpec(t, otherToken, claim.RoleReviewer, testTree)
			if got := driftOf(t, g, r2, testerLoc); len(got) != 0 {
				t.Errorf("the selector alone caused pod drift: %v", got)
			}
			if got := r2.IssueKeepsVolume(testTree, since); got != kept {
				t.Errorf("IssueKeepsVolume after changing the selector = %t, want %t", got, kept)
			}
			reviewerLoc := g.spawn(reviewer)
			if reviewerLoc.Sandbox.PodUID != testerLoc.Sandbox.PodUID {
				t.Fatalf("the reviewer's launch replaced the pod %s, so it shows nothing of a kept pod", testerLoc.Sandbox.PodUID)
			}
			if got := startEnv(lastStart(t, g, otherToken))["LEGION_WORKSPACE"]; got != tc.kept {
				t.Errorf("the reviewer in the kept pod is told LEGION_WORKSPACE %q, want %s", got, tc.kept)
			}
			if actual, err := r2.VirtualWorkspaceOf(reviewerLoc); err != nil || actual != (tc.before != nil) {
				t.Errorf("kept pod virtual = %t, %v; want %t", actual, err, tc.before != nil)
			}
			if err := r2.ReplacePod(g.ctx, runtime.Known{Claim: otherToken, Locator: &reviewerLoc}, stillDue); err != nil {
				t.Fatalf("ReplacePod: %v", err)
			}
			reviewer.Generation, reviewer.BootToken, reviewer.ResumeSessionFile = 2, "boot-reviewer-g2", resumeSession
			next, err := r2.Resume(g.ctx, &reviewerLoc, reviewer)
			if err != nil {
				t.Fatalf("Resume the reviewer in the issue's next pod: %v", err)
			}
			if next.Sandbox.PodUID == testerLoc.Sandbox.PodUID {
				t.Fatalf("the reviewer resumed in the replaced pod %s", testerLoc.Sandbox.PodUID)
			}
			if got := startEnv(lastStart(t, g, otherToken))["LEGION_WORKSPACE"]; got != tc.next {
				t.Errorf("the reviewer in the issue's next pod is told LEGION_WORKSPACE %q, want %s", got, tc.next)
			}
			wantVirtual := tc.next == virtualWorkspace
			if actual, err := r2.VirtualWorkspaceOf(next); err != nil || actual != wantVirtual {
				t.Errorf("next pod virtual = %t, %v; want %t", actual, err, wantVirtual)
			}
			after := g.sandbox(next.Sandbox.Name)
			if got := ownsKeptVolume(after); got != tc.nextKept {
				t.Errorf("the next pod's Sandbox owns a kept volume = %t, want %t", got, tc.nextKept)
			}
			if kept && (after.UID != before.UID || !slices.EqualFunc(after.Spec.VolumeClaimTemplates, before.Spec.VolumeClaimTemplates, sameClaimTemplate)) {
				t.Fatalf("selecting virtual changed the Sandbox or its kept claim template: %s -> %s", before.UID, after.UID)
			}
			if tc.nextKept {
				disk := podDiskSource(t, g.pod(next.Sandbox.Name).Spec)
				if disk.PersistentVolumeClaim == nil || disk.PersistentVolumeClaim.ClaimName != IssueClaimName(otherToken) {
					t.Errorf("next pod's issue disk = %+v, want claim %s", disk, IssueClaimName(otherToken))
				}
			}
			if _, err := r2.VirtualWorkspaceOf(reviewerLoc); err == nil {
				t.Error("a locator for the replaced pod was accepted")
			}
		})
	}
}

func expectMount(t *testing.T, c corev1.Container, name, path string, propagation corev1.MountPropagationMode, readOnly bool) {
	t.Helper()
	i := slices.IndexFunc(c.VolumeMounts, func(m corev1.VolumeMount) bool { return m.Name == name })
	if i < 0 {
		t.Errorf("%s mounts no %s volume: %+v", c.Name, name, c.VolumeMounts)
		return
	}
	m := c.VolumeMounts[i]
	held := corev1.MountPropagationMode("")
	if m.MountPropagation != nil {
		held = *m.MountPropagation
	}
	if m.MountPath != path || held != propagation || m.ReadOnly != readOnly {
		t.Errorf("%s mounts %s as %+v (propagation %q), want at %s, propagation %q, read-only %t", c.Name, name, m, held, path, propagation, readOnly)
	}
}

func containerNames(containers []corev1.Container) []string {
	names := make([]string, len(containers))
	for i, c := range containers {
		names[i] = c.Name
	}
	return names
}
