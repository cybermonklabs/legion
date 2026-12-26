package sandbox

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

type podKind interface {
	roles(issue []claim.Role) []claim.Role
	claimToken(project, issue string, slot claim.Agent) (claim.Token, error)
	prepare(l *launch) error
	labels(project string, l launch) map[string]string
	disk(r *Runtime, l launch) (templates []volumeClaimTemplate, source corev1.VolumeSource)
	secretAnnotations(l launch) map[string]string
	resources(r *Runtime) corev1.ResourceRequirements
	serviceAccount(r *Runtime) string
	asksExtendedRunTime(r *Runtime) bool
	initContainers(r *Runtime, l launch) []corev1.Container
	initVolumes(r *Runtime, l launch) []corev1.Volume
	container() string
	launcherContainer(r *Runtime, l launch, resolved []corev1.EnvVar, providersMounts []corev1.VolumeMount) corev1.Container
	mainVolumes(r *Runtime, l launch) []corev1.Volume
	agentEnv(l launch) []corev1.EnvVar
	provision(ctx context.Context, r *Runtime, l *launch, s *sandbox) error
}

func podKindOf(labels map[string]string) (podKind, error) {
	switch {
	case labels[labelIssue] != "":
		return issuePod{}, nil
	case labels[labelRole] == string(claim.RoleController) && labels[labelTree] == "":
		return controllerPod{}, nil
	}
	return nil, fmt.Errorf("its labels name neither an issue nor the project controller (%s=%q, %s=%q, %s=%q)",
		labelIssue, labels[labelIssue], labelTree, labels[labelTree], labelRole, labels[labelRole])
}

func keptVolume(kind podKind, microVM *MicroVM, virtual bool) bool {
	_, issue := kind.(issuePod)
	return issue && microVM != nil && microVM.KeepVolume && !virtual
}

func (l launch) keepsVolume() bool { return keptVolume(l.kind, l.microVM, l.virtual != nil) }

func keptTemplate(name, volume string) bool { return name == issueVolume && volume == volumeKept }

func ownsKeptVolume(s *sandbox) bool { return holdsKeptVolume(s.Spec.VolumeClaimTemplates) }

func holdsKeptVolume(templates []volumeClaimTemplate) bool {
	return slices.ContainsFunc(templates, func(t volumeClaimTemplate) bool {
		return keptTemplate(t.Metadata.Name, t.Metadata.Labels[labelVolume])
	})
}

func storedOwnsKeptVolume(u *unstructured.Unstructured) bool {
	field, _, _ := unstructured.NestedFieldNoCopy(u.Object, "spec", "volumeClaimTemplates")
	templates, _ := field.([]any)
	for _, template := range templates {
		object, ok := template.(map[string]any)
		if !ok {
			continue
		}
		name, _, _ := unstructured.NestedString(object, "metadata", "name")
		volume, _, _ := unstructured.NestedString(object, "metadata", "labels", labelVolume)
		if keptTemplate(name, volume) {
			return true
		}
	}
	return false
}

type issuePod struct{}

func (issuePod) roles(issue []claim.Role) []claim.Role { return issue }

func (issuePod) container() string { return runtime.IssuePodContainer }

func (issuePod) resources(r *Runtime) corev1.ResourceRequirements { return r.resources.Issue }

func (k issuePod) asksExtendedRunTime(r *Runtime) bool {
	return guaranteedReservation(k.resources(r))
}

func guaranteedReservation(resources corev1.ResourceRequirements) bool {
	for _, name := range []corev1.ResourceName{corev1.ResourceCPU, corev1.ResourceMemory} {
		request, limit := resources.Requests[name], resources.Limits[name]
		if limit.Sign() <= 0 || request.Cmp(limit) != 0 {
			return false
		}
	}
	return true
}

func (issuePod) serviceAccount(r *Runtime) string { return r.pod.ServiceAccount }

func (issuePod) claimToken(project, issue string, slot claim.Agent) (claim.Token, error) {
	return claim.AgentToken(project, issue, slot)
}

func (r *Runtime) issueSlots(ctx context.Context, l *launch) {
	if _, issue := l.kind.(issuePod); !issue {
		return
	}
	l.agentRoles = map[claim.Agent]claim.Role{}
	reading, cancel := call(ctx)
	defer cancel()
	planned, err := r.store.PlanAgents(reading, r.project, l.spec.Issue)
	if err == nil {
		err = r.takeAgentSlots(reading, l, planned)
	}
	if err != nil {
		r.log.Warn("sandbox runtime: a launch cannot read its issue's plan or the App of a role the plan names; its pod gets no slot of a plan agent that no unretired claim of the issue holds, and its update round adds that slot once they read again",
			"claim", l.spec.Claim, "err", err)
	}
	if err := r.takeClaimSlots(ctx, l); err != nil {
		r.log.Warn("sandbox runtime: a launch cannot read its issue's claims, or the App of a role some of them hold; its pod keeps the slots of its plan's agents and gets no slot of a claim it could not resolve, whose start waits for the pod's update round",
			"claim", l.spec.Claim, "err", err)
	}
	l.roles = slices.Clone(l.roles)
	for _, agent := range slices.Sorted(maps.Keys(l.agentRoles)) {
		l.roles = append(l.roles, launcherOf(agent))
	}
	if own := l.slot(); !slices.Contains(l.roles, launcherOf(own)) {
		if names, err := r.namesApp(l.slotRoleContext(reading), l.spec.Issue, l.spec.Role); err != nil || names {
			l.roles = append(l.roles, launcherOf(own))
		}
	}
}

func (l *launch) slotRoleType() plan.Type {
	if l.spec.PlanRole && l.spec.Place.Kind == runtime.PlacePod {
		return plan.Type(l.spec.RoleType)
	}
	return ""
}

func (l *launch) slotRoleContext(ctx context.Context) context.Context {
	if kind := l.slotRoleType(); kind != "" {
		return appauth.WithResolvedRole(ctx, l.spec.Issue, l.spec.Role, kind)
	}
	return ctx
}

func (r *Runtime) takeClaimSlots(ctx context.Context, l *launch) error {
	reading, cancel := call(ctx)
	defer cancel()
	claims, err := r.store.IssueClaims(reading, r.project, l.spec.Issue)
	if err != nil {
		return err
	}
	byRole := map[claim.Role]map[claim.Agent]claim.Role{}
	for _, c := range claims {
		slot, ok := c.Token.Slot()
		if _, planned := l.agentRoles[slot]; !ok || planned || c.Role == "" || supervise.ClaimOver(&c) {
			continue
		}
		if byRole[c.Role] == nil {
			byRole[c.Role] = map[claim.Agent]claim.Role{}
		}
		byRole[c.Role][slot] = c.Role
	}
	var failed []error
	for _, role := range slices.Sorted(maps.Keys(byRole)) {
		if err := r.takeAgentSlots(reading, l, byRole[role]); err != nil {
			failed = append(failed, err)
		}
	}
	return errors.Join(failed...)
}

func (r *Runtime) takeAgentSlots(ctx context.Context, l *launch, agents map[claim.Agent]claim.Role) error {
	slots, err := r.agentSlots(ctx, l.spec.Issue, l.roles, agents)
	if err != nil {
		return err
	}
	for _, agent := range slots {
		l.agentRoles[agent] = agents[agent]
	}
	return nil
}

func (r *Runtime) agentSlots(ctx context.Context, issue string, roles []claim.Role, agents map[claim.Agent]claim.Role) ([]claim.Agent, error) {
	var slots []claim.Agent
	byRole := make(map[claim.Role]bool)
	for _, agent := range slices.Sorted(maps.Keys(agents)) {
		if slices.Contains(roles, launcherOf(agent)) {
			continue
		}
		role := agents[agent]
		names, known := byRole[role]
		if !known {
			var err error
			names, err = r.namesApp(ctx, issue, role)
			if err != nil {
				return nil, fmt.Errorf("the role %s of the agent %s: %w", role, agent, err)
			}
			byRole[role] = names
		}
		if names {
			slots = append(slots, agent)
		}
	}
	return slots, nil
}

func (issuePod) prepare(l *launch) error {
	spec := l.spec
	if spec.Repository.IsZero() {
		return errors.New("no repository: a pod's init container provisions the issue's workspace from one")
	}
	dir, err := issueWorkspaceDir(spec.Repository, spec.Issue, l.virtual != nil)
	if err != nil {
		return err
	}
	l.workspace = dir
	return nil
}

func WorkspaceDir(repository ghrepo.Repository, issue string) (string, error) {
	working, err := workspace.Location(TreeRoot, repository, issue)
	if err != nil {
		return "", err
	}
	return working.Dir, nil
}

func VirtualWorkspaceDir(repository ghrepo.Repository, issue string) (string, error) {
	working, err := workspace.Location(VWSRoot, repository, issue)
	if err != nil {
		return "", err
	}
	return working.Dir, nil
}

func issueWorkspaceDir(repository ghrepo.Repository, issue string, virtual bool) (string, error) {
	if virtual {
		return VirtualWorkspaceDir(repository, issue)
	}
	return WorkspaceDir(repository, issue)
}

func (issuePod) labels(project string, l launch) map[string]string {
	if l.pool {
		return map[string]string{labelProject: project, labelPool: poolGuest}
	}
	return map[string]string{
		labelProject: project,
		labelTree:    labelValue(l.spec.Tree),
		labelIssue:   labelValue(l.spec.Issue),
	}
}

func (issuePod) disk(r *Runtime, l launch) ([]volumeClaimTemplate, corev1.VolumeSource) {
	if l.keepsVolume() {
		templates := keptVolumeTemplates(r.project, labelValue(l.spec.Issue), r.diskSpec(l))
		return templates, corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
			ClaimName: issueClaimName(l.name),
		}}
	}
	return nil, ephemeralDisk(r.diskSpec(l))
}

func ephemeralDisk(spec corev1.PersistentVolumeClaimSpec) corev1.VolumeSource {
	return corev1.VolumeSource{Ephemeral: &corev1.EphemeralVolumeSource{
		VolumeClaimTemplate: &corev1.PersistentVolumeClaimTemplate{Spec: spec},
	}}
}

func keptVolumeTemplates(project, issueLabel string, spec corev1.PersistentVolumeClaimSpec) []volumeClaimTemplate {
	return []volumeClaimTemplate{{
		Metadata: volumeClaimMetadata{Name: issueVolume, Labels: map[string]string{
			labelProject: project,
			labelIssue:   issueLabel,
			labelVolume:  volumeKept,
		}},
		Spec: spec,
	}}
}

func (issuePod) secretAnnotations(l launch) map[string]string {
	return map[string]string{annotationIssue: l.spec.Issue}
}

func (k issuePod) initContainers(r *Runtime, l launch) []corev1.Container {
	legion, resources := r.tools.Legion, k.resources(r)
	command := []string{
		legion, "workspace-init", "provision", "--issue", l.spec.Issue, "--repo", l.spec.Repository.String(),
		"--default-branch", l.spec.DefaultBranch, "--root", TreeRoot,
		"--credential-helper", workspace.GitHubCredentialHelper,
	}
	if place := l.spec.Place; place.Kind == runtime.PlacePod {
		command = append(command, "--task-branch", place.Branch, "--task-revision", place.At)
	}
	if checkout := l.spec.Checkout; checkout.RequestID != "" && l.virtual == nil {
		command = append(command, "--task-checkout-id", checkout.RequestID)
		if l.spec.Place.Kind == runtime.PlacePod {
			command = append(command, "--task-checkout-base", checkout.Base)
		}
	}
	mounts := []corev1.VolumeMount{
		{Name: provisionVolume, MountPath: ProvisionDir, ReadOnly: true},
		{Name: tempVolume, MountPath: initTempDir},
		{Name: issueVolume, MountPath: TreeRoot},
		{Name: configVolume, MountPath: xdgConfigHome},
	}
	var sidecar []corev1.Container
	if l.virtual != nil {
		command = append(command, "--virtual")
		if l.virtual.LazyListing {
			command = append(command, "--listing", "lazy")
		}
		mounts = append(mounts, vwsMount(corev1.MountPropagationHostToContainer))
		sidecar = []corev1.Container{r.vwsSidecar(l)}
	}
	if l.pool {
		return sidecar
	}
	return append(sidecar, corev1.Container{
		Name:            initContainer,
		Image:           r.image,
		Command:         command,
		Env:             r.initEnvironment(l),
		WorkingDir:      TreeRoot,
		VolumeMounts:    mounts,
		Resources:       resources,
		SecurityContext: restrictedContainer(),
	})
}

func (r *Runtime) vwsSidecar(l launch) corev1.Container {
	owner := fmt.Sprintf("%d:%d", podUser, podUser)
	secrets := []corev1.VolumeMount{
		{Name: provisionVolume, MountPath: ProvisionDir, ReadOnly: true},
		{Name: vwsGitCacheVolume, MountPath: vwsGitCacheCADir, ReadOnly: true},
	}
	if l.pool {
		secrets = []corev1.VolumeMount{
			{Name: storeTokenVolume, MountPath: ProvisionDir, ReadOnly: true},
			{Name: storeTokenVolume, MountPath: vwsGitCacheCADir, ReadOnly: true},
		}
	}
	return corev1.Container{
		Name:  vwsContainer,
		Image: r.image,
		Command: []string{
			vwsdBinary, "pod", "--device", vwsDiskDevice, "--run", vwsRunDir, "--owner", owner,
			"--git-cache", l.virtual.GitCache, "--git-cache-ca-file", vwsGitCacheCAFile,
			"--git-token-file", ProvisionDir + "/" + provisionTokenKey, "--repo", l.spec.Repository.String(),
		},
		RestartPolicy: new(corev1.ContainerRestartPolicyAlways),
		StartupProbe: &corev1.Probe{
			ProbeHandler:     corev1.ProbeHandler{Exec: &corev1.ExecAction{Command: []string{vwsdBinary, "status", "--run", vwsRunDir}}},
			PeriodSeconds:    1,
			FailureThreshold: 120,
		},
		VolumeDevices:   []corev1.VolumeDevice{{Name: vwsDiskVolume, DevicePath: vwsDiskDevice}},
		VolumeMounts:    append([]corev1.VolumeMount{vwsMount(corev1.MountPropagationBidirectional)}, secrets...),
		Resources:       vwsResources(),
		SecurityContext: &corev1.SecurityContext{Privileged: new(true), RunAsUser: new(int64(0)), RunAsNonRoot: new(false)},
	}
}

func vwsMount(propagation corev1.MountPropagationMode) corev1.VolumeMount {
	return corev1.VolumeMount{Name: vwsVolume, MountPath: VWSRoot, MountPropagation: &propagation}
}

func vwsResources() corev1.ResourceRequirements {
	reserved := corev1.ResourceList{
		corev1.ResourceCPU:              resource.MustParse("500m"),
		corev1.ResourceMemory:           resource.MustParse("1Gi"),
		corev1.ResourceEphemeralStorage: resource.MustParse("1Gi"),
	}
	return corev1.ResourceRequirements{Requests: reserved, Limits: reserved.DeepCopy()}
}

func (issuePod) initVolumes(r *Runtime, l launch) []corev1.Volume {
	memory := corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{Medium: corev1.StorageMediumMemory}}
	if l.pool {
		disk := claimSpec(r.storageClass, l.virtual.DiskSize, l.kind, l.microVM)
		disk.VolumeMode = new(corev1.PersistentVolumeBlock)
		return []corev1.Volume{
			{Name: storeTokenVolume, VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{
				Medium: corev1.StorageMediumMemory, SizeLimit: new(resource.MustParse(storeTokenSize)),
			}}},
			{Name: tempVolume, VolumeSource: memory},
			{Name: vwsDiskVolume, VolumeSource: ephemeralDisk(disk)},
		}
	}
	items := r.provisionItems()
	if l.virtual != nil {
		items = r.virtualProvisionItems()
	}
	volumes := []corev1.Volume{
		{Name: provisionVolume, VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
			SecretName:  secretName(l.name),
			Items:       items,
			DefaultMode: new(int32(0o440)),
		}}},
		{Name: tempVolume, VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{Medium: corev1.StorageMediumMemory}}},
	}
	if l.virtual == nil {
		return volumes
	}
	disk := claimSpec(r.storageClass, l.virtual.DiskSize, l.kind, l.microVM)
	disk.VolumeMode = new(corev1.PersistentVolumeBlock)
	return append(volumes,
		corev1.Volume{Name: vwsGitCacheVolume, VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
			SecretName:  secretName(l.name),
			Items:       []corev1.KeyToPath{{Key: gitCacheCASecretKey, Path: gitCacheCAKey}},
			DefaultMode: new(int32(0o440)),
		}}},
		corev1.Volume{Name: vwsDiskVolume, VolumeSource: ephemeralDisk(disk)},
	)
}

func (r *Runtime) provisionItems() []corev1.KeyToPath {
	return append([]corev1.KeyToPath{
		{Key: provisionTokenKey, Path: provisionTokenKey}, {Key: cacheTokenKey, Path: cacheTokenKey},
	}, r.gitOriginItems()...)
}

func (r *Runtime) virtualProvisionItems() []corev1.KeyToPath {
	return append([]corev1.KeyToPath{
		{Key: provisionTokenKey, Path: provisionTokenKey}, {Key: gitCacheCASecretKey, Path: gitCacheCASecretKey},
	}, r.gitOriginItems()...)
}

func (r *Runtime) provisionData(token, bearer string) map[string][]byte {
	return r.withGitOriginCA(map[string][]byte{provisionTokenKey: []byte(token), cacheTokenKey: []byte(bearer)})
}

func (k issuePod) launcherContainer(r *Runtime, l launch, resolved []corev1.EnvVar, providersMounts []corev1.VolumeMount) corev1.Container {
	shared := []corev1.VolumeMount{
		{Name: issueVolume, MountPath: TreeRoot},
		{Name: configVolume, MountPath: xdgConfigHome},
	}
	var flags []string
	var extra []corev1.VolumeMount
	switch {
	case l.pool:
		shared = append(shared, vwsMount(corev1.MountPropagationHostToContainer))
		flags = append(flags, "--"+launcher.PoolFlag)
		extra = append(extra,
			corev1.VolumeMount{Name: poolTokenVolume, MountPath: RolesDir + "/" + launcher.PoolTokenDirName, ReadOnly: true},
			corev1.VolumeMount{Name: storeTokenVolume, MountPath: RolesDir + "/" + launcher.StoreTokenDirName},
			corev1.VolumeMount{Name: tempVolume, MountPath: RolesDir + "/" + launcher.WorkspaceInitTempDirName},
		)
	case l.virtual != nil:
		shared = append(shared, vwsMount(corev1.MountPropagationHostToContainer))
		flags = append(flags, "--"+launcher.WorkspaceFlag, l.workspace)
	}
	if r.testPostgres {
		flags = append(flags, "--test-postgres")
		if r.testPostgresDisk != nil {
			flags = append(flags, "--test-postgres-disk")
		}
		extra = append(extra, corev1.VolumeMount{Name: testPGVolume, MountPath: TestPGDir})
	}
	microVMFlags, tokenMounts := microVMLauncher(r, l, WorkloadIdentityDir)
	flags = append(flags, microVMFlags...)
	extra = append(extra, tokenMounts...)
	return r.rolesDirLauncher(k, l, resolved, providersMounts, shared, flags, extra)
}

func (r *Runtime) rolesDirLauncher(k podKind, l launch, resolved []corev1.EnvVar, providersMounts, shared []corev1.VolumeMount, flags []string, extra []corev1.VolumeMount) corev1.Container {
	roles, own := r.rolesDirLayout(l)
	return corev1.Container{
		Name:  k.container(),
		Image: r.image,
		Command: slices.Concat([]string{r.tools.Legion, "launcher", connectFlag, r.streamURL, "--sandbox", l.name}, roles, flags,
			[]string{"--stop-grace", r.terminationGrace.String()}, r.sessionProxyFlags()),
		Env:             resolved,
		WorkingDir:      l.workingDir(),
		VolumeMounts:    homeMountsView(slices.Concat(shared, own, extra, r.podTokenMounts(), providersMounts, r.pod.VolumeMounts)),
		Resources:       k.resources(r),
		SecurityContext: restrictedContainer(),
	}
}

func (r *Runtime) rolesDirLayout(l launch) (command []string, mounts []corev1.VolumeMount) {
	command = make([]string, 0, 2+2*len(l.roles))
	command = append(command, "--roles-dir", RolesDir)
	for _, role := range l.roles {
		command = append(command, roleFlag, string(role))
	}
	if _, issue := l.kind.(issuePod); issue {
		mounts = []corev1.VolumeMount{
			{Name: roleRuntimeVolume, MountPath: RolesDir},
			{Name: roleHomesVolume, MountPath: RoleHomesDir},
		}
		if r.agentSecrets != nil {
			mounts = append(mounts, corev1.VolumeMount{Name: roleBrokerKeysVolume, MountPath: RolesDir + "/" + launcher.RoleBrokerKeysDir})
		}
		if !l.pool {
			mounts = append(mounts, corev1.VolumeMount{Name: roleSecretsVolume, MountPath: RolesDir + "/" + launcher.RoleCredentialsDir, ReadOnly: true})
		}
		return command, mounts
	}
	for _, role := range l.roles {
		dir := roleDir(role)
		mounts = append(mounts,
			corev1.VolumeMount{Name: roleVolume(claim.SlotVolumeLauncher, role), MountPath: dir + "/" + launcher.RoleLauncherDir, ReadOnly: true},
			corev1.VolumeMount{Name: roleVolume(claim.SlotVolumeGH, role), MountPath: dir + "/" + launcher.RoleGHDir, ReadOnly: true},
			corev1.VolumeMount{Name: roleVolume(claim.SlotVolumePrivate, role), MountPath: dir + "/" + launcher.RolePrivateDir},
			corev1.VolumeMount{Name: roleVolume(claim.SlotVolumeState, role), MountPath: dir + "/" + launcher.RoleStateDir},
		)
		if r.agentSecrets != nil {
			mounts = append(mounts, corev1.VolumeMount{Name: roleVolume(claim.SlotVolumeAgentSecretsKey, role), MountPath: dir + "/" + launcher.RoleAgentSecretsDir})
		}
	}
	return command, append(mounts, corev1.VolumeMount{Name: roleHomesVolume, MountPath: RoleHomesDir})
}

const roleFlag = "--role"

func templateRoles(s *sandbox) []claim.Role {
	return builtRoles(s.Spec.PodTemplate.Spec)
}

func lackedRoles(built, roles []claim.Role) []claim.Role {
	if len(built) == 0 {
		return nil
	}
	var lacking []claim.Role
	for _, role := range roles {
		if !slices.Contains(built, role) && !slices.Contains(lacking, role) {
			lacking = append(lacking, role)
		}
	}
	return lacking
}

func builtRoles(spec corev1.PodSpec) []claim.Role {
	var roles []claim.Role
	for _, container := range spec.Containers {
		for i := 0; i+1 < len(container.Command); i++ {
			if container.Command[i] == roleFlag {
				roles = append(roles, claim.Role(container.Command[i+1]))
				i++
			}
		}
	}
	return roles
}

func (r *Runtime) sandboxRoles(s *sandbox) []claim.Role {
	var roles []claim.Role
	if kind, err := podKindOf(s.Labels); err == nil {
		roles = slices.Clone(kind.roles(r.issueRoles))
	}
	for _, role := range templateRoles(s) {
		if !slices.Contains(roles, role) {
			roles = append(roles, role)
		}
	}
	return roles
}

func microVMLauncher(r *Runtime, l launch, tokenDir string) (flags []string, mounts []corev1.VolumeMount) {
	if l.microVM == nil {
		return nil, nil
	}
	flags = []string{"--" + launcher.MicroVMFlag}
	endpoint := metadataEndpointForPod(r, l.kind, l.microVM)
	if endpoint == nil {
		return flags, nil
	}
	flags = append(flags, "--metadata-workload-pool", endpoint.WorkloadPool, "--metadata-identity-provider", endpoint.IdentityProvider)
	if endpoint.ServiceAccount != "" {
		flags = append(flags, "--metadata-service-account", endpoint.ServiceAccount)
	}
	return flags, []corev1.VolumeMount{{Name: workloadIdentityTokenVolume, MountPath: tokenDir, ReadOnly: true}}
}

func metadataEndpointForPod(r *Runtime, kind podKind, vm *MicroVM) *MetadataEndpoint {
	if vm == nil || vm.Metadata == nil {
		return nil
	}
	if _, controller := kind.(controllerPod); controller && vm.Metadata.ServiceAccount != "" &&
		(controllerPod{}).serviceAccount(r) != r.pod.ServiceAccount {
		separate := *vm.Metadata
		separate.ServiceAccount = ""
		return &separate
	}
	return vm.Metadata
}

func (issuePod) mainVolumes(r *Runtime, l launch) []corev1.Volume {
	volumes := append(roleHomesVolumes(), corev1.Volume{Name: roleRuntimeVolume, VolumeSource: corev1.VolumeSource{
		EmptyDir: &corev1.EmptyDirVolumeSource{Medium: corev1.StorageMediumMemory},
	}})
	if l.virtual != nil {
		volumes = append(volumes, corev1.Volume{Name: vwsVolume, VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{
			Medium: corev1.StorageMediumMemory, SizeLimit: new(resource.MustParse("16Mi")),
		}}})
	}
	if l.pool {
		volumes = append(volumes, corev1.Volume{Name: poolTokenVolume, VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
			SecretName: poolSecretName(l.name), Items: []corev1.KeyToPath{{Key: LauncherTokenFile, Path: LauncherTokenFile}},
			DefaultMode: new(int32(0o440)),
		}}})
	} else {
		volumes = append(volumes, issueRoleSecrets(l))
	}
	if !r.testPostgres {
		return volumes
	}
	cluster := corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}
	if size := r.testPostgresDisk; size != nil {
		cluster = ephemeralDisk(claimSpec(r.storageClass, *size, l.kind, l.microVM))
	}
	return append(volumes, corev1.Volume{Name: testPGVolume, VolumeSource: cluster})
}

func roleHomesVolumes() []corev1.Volume {
	return []corev1.Volume{{Name: roleHomesVolume, VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}}}
}

func (issuePod) agentEnv(l launch) []corev1.EnvVar {
	var trailer, review []corev1.EnvVar
	if l.spec.IssueTrailer != "" {
		trailer = []corev1.EnvVar{{Name: "LEGION_ISSUE_TRAILER", Value: l.spec.IssueTrailer}}
	}
	if head, base := l.reviewObjects(); head != "" {
		review = []corev1.EnvVar{
			{Name: workspace.ReviewHeadEnv, Value: head},
			{Name: workspace.ReviewBaseEnv, Value: base},
		}
	}
	return slices.Concat(
		[]corev1.EnvVar{
			{Name: "LEGION_TREE", Value: l.spec.Tree},
			{Name: "LEGION_ISSUE", Value: l.spec.Issue},
		},
		trailer,
		[]corev1.EnvVar{{Name: "LEGION_WORKSPACE", Value: l.workspace}},
		review,
		ghAgentEnv(l),
		[]corev1.EnvVar{
			{Name: "UV_PYTHON_INSTALL_DIR", Value: uvPythonDir(l.spec.Issue)},
			{Name: "UV_CACHE_DIR", Value: uvCacheDir},
			{Name: "UV_LINK_MODE", Value: uvLinkMode},
		},
	)
}

func ghAgentEnv(l launch) []corev1.EnvVar {
	return []corev1.EnvVar{
		{Name: "GH_CONFIG_DIR", Value: ghconfig.Dir(GHConfigDir, l.gitHubDefault)},
		{Name: "GH_TOKEN", Value: ""},
		{Name: "GITHUB_TOKEN", Value: ""},
		{Name: "GH_HOST", Value: ""},
		{Name: "LEGION_GH_OWNERS_DIR", Value: GHConfigDir},
		{Name: "LEGION_GH_PATH", Value: l.gh},
	}
}

func (issuePod) provision(ctx context.Context, r *Runtime, l *launch, s *sandbox) error {
	if place := l.spec.Place; place.Kind != runtime.PlacePod {
		branches, err := r.store.RunningTaskBranches(ctx, r.project, l.spec.Issue)
		if err != nil {
			return err
		}
		if place.Kind == runtime.PlaceWorktree && place.At != "" {
			// Role init applies the launch revision. Workspace init restores the branch tip.
			branches = slices.DeleteFunc(slices.Clone(branches), func(branch string) bool { return branch == place.Branch })
		}
		if len(branches) != 0 && r.readActiveTaskPlacements != nil {
			reading, cancel := call(ctx)
			active, err := r.readActiveTaskPlacements(reading, l.spec.Issue)
			cancel()
			if err != nil {
				return fmt.Errorf("read placements before restoring %s's task copies: %w", l.spec.Issue, err)
			}
			switch active.Mode {
			case TaskPlacementsLegacy:
			case TaskPlacementsNative:
				branches = slices.DeleteFunc(slices.Clone(branches), func(branch string) bool {
					return slices.ContainsFunc(active.Places, func(place runtime.Place) bool {
						return place.Branch == branch && (place.Kind == runtime.PlacePod || (place.Kind == runtime.PlaceWorktree && place.At != ""))
					})
				})
			default:
				return fmt.Errorf("read an unknown placement mode %d before restoring %s's task copies", active.Mode, l.spec.Issue)
			}
		}
		l.taskBranches = branches
	}
	minting, cancel := call(ctx)
	token, err := r.tokens.Token(minting, l.spec.Repository)
	cancel()
	if err != nil {
		return fmt.Errorf("mint the provisioning token for %s: %w", l.spec.Repository, err)
	}
	var data map[string][]byte
	if l.virtual != nil {
		ca, err := r.gitCacheCA(ctx)
		if err != nil {
			return err
		}
		data = r.withGitOriginCA(map[string][]byte{provisionTokenKey: []byte(token), gitCacheCASecretKey: ca})
	} else {
		cache, err := r.ensureRepositoryCache(ctx, l.spec.Repository)
		if err != nil {
			return err
		}
		if err := r.awaitCacheService(ctx, l.spec.Repository, cache); err != nil {
			return err
		}
		bearer := r.cacheBearer(cache.Name)
		if bearer == "" {
			return fmt.Errorf("the repository cache %s of %s holds no token", cache.Name, l.spec.Repository)
		}
		data = r.provisionData(token, bearer)
	}
	if err := r.upsertSecret(ctx, corev1.Secret{
		ObjectMeta: r.secretMeta(s, *l, secretName(s.Name)),
		Type:       corev1.SecretTypeOpaque,
		Data:       data,
	}); err != nil {
		return fmt.Errorf("write its provisioning secret: %w", err)
	}
	return nil
}

type controllerPod struct{}

func (controllerPod) roles([]claim.Role) []claim.Role { return []claim.Role{claim.RoleController} }

func (controllerPod) container() string { return runtime.ControllerPodContainer }

func (controllerPod) resources(r *Runtime) corev1.ResourceRequirements { return r.resources.Controller }

func (controllerPod) asksExtendedRunTime(*Runtime) bool { return true }

func (controllerPod) serviceAccount(r *Runtime) string {
	return cmp.Or(r.pod.ControllerServiceAccount, r.pod.ServiceAccount)
}

func (controllerPod) claimToken(project, _ string, _ claim.Agent) (claim.Token, error) {
	return claim.ControllerToken(project), nil
}

func (controllerPod) prepare(l *launch) error {
	l.workspace = TreeRoot
	return nil
}

func (controllerPod) labels(project string, _ launch) map[string]string {
	return map[string]string{labelProject: project, labelRole: string(claim.RoleController)}
}

func (controllerPod) disk(r *Runtime, l launch) ([]volumeClaimTemplate, corev1.VolumeSource) {
	templates := []volumeClaimTemplate{{
		Metadata: volumeClaimMetadata{Name: issueVolume, Labels: r.labels(l)},
		Spec:     r.diskSpec(l),
	}}
	return templates, corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
		ClaimName: issueClaimName(l.name),
	}}
}

func (controllerPod) secretAnnotations(launch) map[string]string { return nil }

func (controllerPod) initContainers(*Runtime, launch) []corev1.Container { return nil }

func (k controllerPod) launcherContainer(r *Runtime, l launch, resolved []corev1.EnvVar, providersMounts []corev1.VolumeMount) corev1.Container {
	if r.sessionWriterAudience() != "" {
		return k.rolesDirContainer(r, l, resolved, providersMounts)
	}
	role := claim.RoleController
	command := []string{
		r.tools.Legion, "launcher", connectFlag, r.streamURL, "--token-file", LauncherDir + "/" + LauncherTokenFile,
		"--sandbox", l.name, roleFlag, string(role), "--private-dir", LauncherPrivateDir,
	}
	mounts := []corev1.VolumeMount{
		{Name: issueVolume, MountPath: TreeRoot},
		{Name: roleVolume(claim.SlotVolumeLauncher, role), MountPath: LauncherDir, ReadOnly: true},
		{Name: roleVolume(claim.SlotVolumePrivate, role), MountPath: LauncherPrivateDir},
		{Name: roleVolume(claim.SlotVolumeState, role), MountPath: StateDir},
		{Name: configVolume, MountPath: xdgConfigHome},
		{Name: roleVolume(claim.SlotVolumeGH, role), MountPath: GHConfigDir, ReadOnly: true},
	}
	flags, tokenMounts := microVMLauncher(r, l, ControllerWorkloadIdentityDir)
	command = append(command, flags...)
	mounts = append(mounts, tokenMounts...)
	return corev1.Container{
		Name:            k.container(),
		Image:           r.image,
		Command:         slices.Concat(command, []string{"--stop-grace", r.terminationGrace.String()}, r.sessionProxyFlags()),
		Env:             resolved,
		WorkingDir:      l.workspace,
		VolumeMounts:    slices.Concat(mounts, providersMounts, agentSecretsMounts(r.agentSecrets, role, r.exchangeIn()), r.pod.VolumeMounts),
		Resources:       k.resources(r),
		SecurityContext: restrictedContainer(),
	}
}

func (k controllerPod) rolesDirContainer(r *Runtime, l launch, resolved []corev1.EnvVar, providersMounts []corev1.VolumeMount) corev1.Container {
	flags, tokenMounts := microVMLauncher(r, l, WorkloadIdentityDir)
	return r.rolesDirLauncher(k, l, resolved, providersMounts, []corev1.VolumeMount{
		{Name: issueVolume, MountPath: TreeRoot},
		{Name: configVolume, MountPath: xdgConfigHome},
	}, flags, tokenMounts)
}

func (controllerPod) mainVolumes(r *Runtime, _ launch) []corev1.Volume {
	if r.sessionWriterAudience() == "" {
		return nil
	}
	return roleHomesVolumes()
}

func (controllerPod) initVolumes(*Runtime, launch) []corev1.Volume { return nil }

func (controllerPod) agentEnv(l launch) []corev1.EnvVar {
	env := []corev1.EnvVar{{Name: "LEGION_CONTROLLER", Value: "1"}}
	return append(env, ghAgentEnv(l)...)
}

func (controllerPod) provision(context.Context, *Runtime, *launch, *sandbox) error { return nil }
