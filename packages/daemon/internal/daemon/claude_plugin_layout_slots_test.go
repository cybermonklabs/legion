package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghconfig"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghroute"
	"github.com/cybermonklabs/legion/packages/daemon/internal/launcher"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/sandbox"
)

const (
	layoutRoleRuntimeVolume    = "role-runtime"
	layoutRoleSecretsVolume    = "role-secrets"
	layoutRoleHomesVolume      = "role-homes"
	layoutRoleBrokerKeysVolume = "role-broker-keys"
)

const layoutOlderLeakCheckTag = "leak-check-v45"

func layoutLeakCheckTag(image, older string) string {
	if image == older {
		return layoutOlderLeakCheckTag
	}
	return ghroute.ReadsProvenCheckTag
}

func layoutSharedVolume(name string) bool {
	return name == layoutRoleRuntimeVolume || name == layoutRoleSecretsVolume || name == layoutRoleBrokerKeysVolume
}

func layoutOlderSlotsConfig(rc *rest.Config, image string, written *layoutOlderTemplates) *rest.Config {
	older := rest.CopyConfig(rc)
	older.Wrap(func(next http.RoundTripper) http.RoundTripper { return layoutOlderSlotsTransport{next, image, written} })
	return older
}

type layoutOlderSlotsTransport struct {
	http.RoundTripper
	image   string
	written *layoutOlderTemplates
}

type layoutOlderTemplates struct {
	mu   sync.Mutex
	pods map[string]corev1.PodSpec
}

func (w *layoutOlderTemplates) pod(namespace, name string) (corev1.PodSpec, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	pod, ok := w.pods[namespace+"/"+name]
	return pod, ok
}

func (w *layoutOlderTemplates) record(req *http.Request, body []byte) error {
	parts := layoutSandboxPath(req)
	name := ""
	var template json.RawMessage
	if req.Method == http.MethodPost {
		var sandbox struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Spec struct {
				PodTemplate json.RawMessage `json:"podTemplate"`
			} `json:"spec"`
		}
		if err := json.Unmarshal(body, &sandbox); err != nil {
			return err
		}
		name, template = sandbox.Metadata.Name, sandbox.Spec.PodTemplate
	} else {
		var ops []struct {
			Op    string          `json:"op"`
			Path  string          `json:"path"`
			Value json.RawMessage `json:"value"`
		}
		if err := json.Unmarshal(body, &ops); err != nil {
			return err
		}
		name = parts[4]
		for _, op := range ops {
			if op.Path == "/spec/podTemplate" && (op.Op == "add" || op.Op == "replace") {
				template = op.Value
			}
		}
	}
	var pod struct {
		Spec corev1.PodSpec `json:"spec"`
	}
	if err := json.Unmarshal(template, &pod); err != nil {
		return fmt.Errorf("read the written pod template: %w", err)
	}
	if name == "" {
		return errors.New("the written Sandbox has no name")
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.pods == nil {
		w.pods = map[string]corev1.PodSpec{}
	}
	w.pods[parts[2]+"/"+name] = pod.Spec
	return nil
}

func (t layoutOlderSlotsTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	rewrite := layoutOlderSlotsRewrite(req)
	if rewrite == nil || req.Body == nil || req.Body == http.NoBody {
		return t.RoundTripper.RoundTrip(req)
	}
	body, err := io.ReadAll(req.Body)
	if err = errors.Join(err, req.Body.Close()); err != nil {
		return nil, err
	}
	rewritten, err := rewrite(body, t.image)
	if err != nil {
		return nil, fmt.Errorf("write %s %s in the older image's slot layout: %w", req.Method, req.URL.Path, err)
	}
	out := req.Clone(req.Context())
	out.Body = io.NopCloser(bytes.NewReader(rewritten))
	if bytes.Equal(rewritten, body) {
		return t.RoundTripper.RoundTrip(out)
	}
	out.ContentLength = int64(len(rewritten))
	out.Header.Del("Content-Length")
	out.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(rewritten)), nil }
	resp, err := t.RoundTripper.RoundTrip(out)
	if err != nil || resp.StatusCode < 200 || resp.StatusCode > 299 {
		return resp, err
	}
	if err := t.written.record(req, rewritten); err != nil {
		return nil, errors.Join(fmt.Errorf("record %s %s in the older image's slot layout: %w", req.Method, req.URL.Path, err), resp.Body.Close())
	}
	return resp, nil
}

func layoutSandboxPath(req *http.Request) []string {
	_, path, ok := strings.Cut(strings.TrimSuffix(req.URL.Path, "/"), "/apis/agents.x-k8s.io/")
	if !ok {
		return nil
	}
	parts := strings.Split(path, "/")
	if len(parts) < 4 || parts[0] == "" || parts[1] != "namespaces" || parts[2] == "" || parts[3] != "sandboxes" {
		return nil
	}
	return parts
}

func layoutOlderSlotsRewrite(req *http.Request) func([]byte, string) ([]byte, error) {
	parts := layoutSandboxPath(req)
	if parts == nil {
		return nil
	}
	switch {
	case req.Method == http.MethodPost && len(parts) == 4:
		return layoutOlderSlotsSandbox
	case req.Method == http.MethodPatch && len(parts) == 5 && parts[4] != "":
		contentType, _, err := mime.ParseMediaType(req.Header.Get("Content-Type"))
		if err == nil && contentType == string(types.JSONPatchType) {
			return layoutOlderSlotsPatch
		}
	}
	return nil
}

func layoutOlderSlotsSandbox(body []byte, image string) ([]byte, error) {
	var object, spec map[string]json.RawMessage
	if err := json.Unmarshal(body, &object); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(object["spec"], &spec); err != nil {
		return nil, fmt.Errorf("read the Sandbox's spec: %w", err)
	}
	template, err := layoutOlderSlotsTemplate(spec["podTemplate"], image)
	if err != nil {
		return nil, err
	}
	if template == nil {
		return body, nil
	}
	spec["podTemplate"] = template
	if object["spec"], err = json.Marshal(spec); err != nil {
		return nil, err
	}
	return json.Marshal(object)
}

func layoutOlderSlotsPatch(body []byte, image string) ([]byte, error) {
	var ops []map[string]json.RawMessage
	if err := json.Unmarshal(body, &ops); err != nil {
		return nil, err
	}
	changed := false
	for _, op := range ops {
		var path, action string
		if err := json.Unmarshal(op["path"], &path); err != nil {
			return nil, fmt.Errorf("read a patch operation's path: %w", err)
		}
		if path != "/spec/podTemplate" {
			continue
		}
		if err := json.Unmarshal(op["op"], &action); err != nil {
			return nil, fmt.Errorf("read a patch operation's op: %w", err)
		}
		if action != "add" && action != "replace" {
			continue
		}
		template, err := layoutOlderSlotsTemplate(op["value"], image)
		if err != nil {
			return nil, err
		}
		if template != nil {
			op["value"] = template
			changed = true
		}
	}
	if !changed {
		return body, nil
	}
	return json.Marshal(ops)
}

func layoutOlderSlotsTemplate(raw json.RawMessage, image string) (json.RawMessage, error) {
	var template map[string]json.RawMessage
	if err := json.Unmarshal(raw, &template); err != nil {
		return nil, fmt.Errorf("read the pod template: %w", err)
	}
	var pod corev1.PodSpec
	if err := json.Unmarshal(template["spec"], &pod); err != nil {
		return nil, fmt.Errorf("read the pod template's spec: %w", err)
	}
	changed, err := layoutOlderSlots(&pod, image)
	if err != nil {
		return nil, err
	}
	if !changed {
		return nil, nil
	}
	spec, err := json.Marshal(pod)
	if err != nil {
		return nil, err
	}
	template["spec"] = spec
	return json.Marshal(template)
}

func layoutOlderSlots(pod *corev1.PodSpec, image string) (bool, error) {
	at := slices.IndexFunc(pod.Volumes, func(v corev1.Volume) bool { return v.Name == layoutRoleSecretsVolume })
	if at < 0 {
		return false, nil
	}
	index := slices.IndexFunc(pod.Containers, func(c corev1.Container) bool { return c.Name == runtime.IssuePodContainer })
	if index < 0 || pod.Containers[index].Image != image {
		return false, nil
	}
	shared := pod.Volumes[at].Projected
	if shared == nil {
		return false, fmt.Errorf("the %s volume is not a projection", layoutRoleSecretsVolume)
	}
	container := &pod.Containers[index]
	roles := layoutPodRoles(*container)
	if len(roles) == 0 {
		return false, errors.New("the roles container names no --role")
	}
	homeVolume := slices.IndexFunc(pod.Volumes, func(v corev1.Volume) bool { return v.Name == layoutRoleHomesVolume })
	homeMount := slices.IndexFunc(container.VolumeMounts, func(m corev1.VolumeMount) bool { return m.Name == layoutRoleHomesVolume })
	if homeVolume < 0 || homeMount < 0 {
		return false, fmt.Errorf("the roles container has no %s volume and mount", layoutRoleHomesVolume)
	}
	brokerKeys := slices.ContainsFunc(pod.Volumes, func(v corev1.Volume) bool { return v.Name == layoutRoleBrokerKeysVolume })
	memory := corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{Medium: corev1.StorageMediumMemory}}
	mode := int32(0o440)
	var volumes, keys []corev1.Volume
	var mounts []corev1.VolumeMount
	for _, role := range roles {
		source := layoutSlotSource(shared, role)
		if source == nil {
			return false, fmt.Errorf("the %s volume holds no launcher token for %s", layoutRoleSecretsVolume, role)
		}
		var gh []corev1.KeyToPath
		for _, item := range source.Items {
			if file, ok := strings.CutPrefix(item.Path, role+"/"+launcher.RoleGHDir+"/"); ok {
				gh = append(gh, corev1.KeyToPath{Key: item.Key, Path: file})
			}
		}
		ghSource := memory
		if len(gh) > 0 {
			ghSource = corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: source.Name, Items: gh, DefaultMode: &mode}}
		}
		agent := claim.Agent(role)
		volumes = append(volumes,
			corev1.Volume{Name: claim.SlotVolume(claim.SlotVolumeLauncher, agent), VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
				SecretName: source.Name, Items: []corev1.KeyToPath{{Key: launcher.LauncherTokenFile, Path: launcher.LauncherTokenFile}}, DefaultMode: &mode,
			}}},
			corev1.Volume{Name: claim.SlotVolume(claim.SlotVolumePrivate, agent), VolumeSource: memory},
			corev1.Volume{Name: claim.SlotVolume(claim.SlotVolumeState, agent), VolumeSource: memory},
			corev1.Volume{Name: claim.SlotVolume(claim.SlotVolumeGH, agent), VolumeSource: ghSource},
		)
		mounts = append(mounts, layoutSlotMounts(role, brokerKeys)...)
		if brokerKeys {
			keys = append(keys, corev1.Volume{Name: claim.SlotVolume(claim.SlotVolumeAgentSecretsKey, agent), VolumeSource: corev1.VolumeSource{
				EmptyDir: &corev1.EmptyDirVolumeSource{Medium: corev1.StorageMediumMemory, SizeLimit: resource.NewQuantity(1<<20, resource.BinarySI)},
			}})
		}
	}
	var convertedVolumes []corev1.Volume
	for i, volume := range pod.Volumes {
		switch {
		case i == homeVolume:
			convertedVolumes = append(convertedVolumes, volumes...)
		case volume.Name == layoutRoleBrokerKeysVolume:
			convertedVolumes = append(convertedVolumes, keys...)
		}
		if !layoutSharedVolume(volume.Name) {
			convertedVolumes = append(convertedVolumes, volume)
		}
	}
	var convertedMounts []corev1.VolumeMount
	for i, mount := range container.VolumeMounts {
		if i == homeMount {
			convertedMounts = append(convertedMounts, mounts...)
		}
		if !layoutSharedVolume(mount.Name) {
			convertedMounts = append(convertedMounts, mount)
		}
	}
	pod.Volumes, container.VolumeMounts = convertedVolumes, convertedMounts
	return true, nil
}

func layoutSlotMounts(role string, broker bool) []corev1.VolumeMount {
	slot := func(prefix string) string { return claim.SlotVolume(prefix, claim.Agent(role)) }
	dir := sandbox.RolesDir + "/" + role + "/"
	mounts := []corev1.VolumeMount{
		{Name: slot(claim.SlotVolumeLauncher), MountPath: dir + launcher.RoleLauncherDir, ReadOnly: true},
		{Name: slot(claim.SlotVolumeGH), MountPath: dir + launcher.RoleGHDir, ReadOnly: true},
		{Name: slot(claim.SlotVolumePrivate), MountPath: dir + launcher.RolePrivateDir},
		{Name: slot(claim.SlotVolumeState), MountPath: dir + launcher.RoleStateDir},
	}
	if broker {
		mounts = append(mounts, corev1.VolumeMount{Name: slot(claim.SlotVolumeAgentSecretsKey), MountPath: dir + launcher.RoleAgentSecretsDir})
	}
	return mounts
}

func layoutSlotSource(shared *corev1.ProjectedVolumeSource, role string) *corev1.SecretProjection {
	token := role + "/" + launcher.RoleLauncherDir + "/" + launcher.LauncherTokenFile
	for _, source := range shared.Sources {
		if source.Secret != nil && slices.ContainsFunc(source.Secret.Items, func(item corev1.KeyToPath) bool {
			return item.Key == launcher.LauncherTokenFile && item.Path == token
		}) {
			return source.Secret
		}
	}
	return nil
}

func layoutPodRoles(container corev1.Container) []string {
	var roles []string
	for i := 0; i+1 < len(container.Command); i++ {
		if container.Command[i] == "--role" {
			roles = append(roles, container.Command[i+1])
			i++
		}
	}
	return roles
}

func layoutRequireOlderSlots(pod corev1.PodSpec, broker bool, sandboxName string) error {
	index := slices.IndexFunc(pod.Containers, func(c corev1.Container) bool { return c.Name == runtime.IssuePodContainer })
	if index < 0 {
		return fmt.Errorf("no %s container", runtime.IssuePodContainer)
	}
	container := pod.Containers[index]
	var problems []error
	volumes := make(map[string]corev1.VolumeSource, len(pod.Volumes))
	for _, volume := range pod.Volumes {
		if layoutSharedVolume(volume.Name) {
			problems = append(problems, fmt.Errorf("volume %s is the head daemon's shared layout", volume.Name))
		}
		volumes[volume.Name] = volume.VolumeSource
	}
	names := layoutPodRoles(container)
	if len(names) == 0 {
		problems = append(problems, errors.New("the roles container names no --role"))
	}
	if at := slices.Index(container.Command, "--roles-dir"); at < 0 || at+1 >= len(container.Command) || container.Command[at+1] != sandbox.RolesDir {
		problems = append(problems, fmt.Errorf("the roles container's --roles-dir is not %s", sandbox.RolesDir))
	}
	if _, ok := volumes[layoutRoleHomesVolume]; !ok || !slices.ContainsFunc(container.VolumeMounts, func(m corev1.VolumeMount) bool {
		return m.Name == layoutRoleHomesVolume && m.MountPath == sandbox.RoleHomesDir && !m.ReadOnly
	}) {
		problems = append(problems, fmt.Errorf("the roles container lacks the %s volume at %s", layoutRoleHomesVolume, sandbox.RoleHomesDir))
	}
	for _, role := range names {
		slot := claim.Agent(role)
		launcherName := claim.SlotVolume(claim.SlotVolumeLauncher, slot)
		launcherSecret := volumes[launcherName].Secret
		for _, want := range layoutSlotMounts(role, broker) {
			mounted := slices.ContainsFunc(container.VolumeMounts, func(m corev1.VolumeMount) bool {
				return m.Name == want.Name && m.MountPath == want.MountPath && m.ReadOnly == want.ReadOnly &&
					m.SubPath == "" && m.SubPathExpr == ""
			})
			if !mounted {
				problems = append(problems, fmt.Errorf("role %s lacks mount %s at %s (readOnly %t)", role, want.Name, want.MountPath, want.ReadOnly))
			}
			source := volumes[want.Name]
			memory := source.EmptyDir != nil && source.EmptyDir.Medium == corev1.StorageMediumMemory
			var valid bool
			switch want.Name {
			case launcherName:
				valid = layoutOlderSecret(launcherSecret) && launcherSecret.SecretName == sandboxName+"-"+role+"-boot" && len(launcherSecret.Items) == 1 &&
					launcherSecret.Items[0].Key == launcher.LauncherTokenFile && launcherSecret.Items[0].Path == launcher.LauncherTokenFile
			case claim.SlotVolume(claim.SlotVolumeGH, slot):
				valid = memory && source.EmptyDir.SizeLimit == nil ||
					layoutOlderSecret(source.Secret) && launcherSecret != nil && source.Secret.SecretName == launcherSecret.SecretName &&
						!slices.ContainsFunc(source.Secret.Items, func(item corev1.KeyToPath) bool { return !layoutOlderGHItem(item) }) &&
						layoutOlderGHPaired(source.Secret.Items) &&
						slices.ContainsFunc(source.Secret.Items, func(item corev1.KeyToPath) bool { return item.Key == sandbox.GitHubPairsKey }) &&
						slices.ContainsFunc(source.Secret.Items, func(item corev1.KeyToPath) bool { return item.Key == sandbox.PrepushRepositoriesKey })
			case claim.SlotVolume(claim.SlotVolumeAgentSecretsKey, slot):
				valid = memory && source.EmptyDir.SizeLimit != nil && source.EmptyDir.SizeLimit.CmpInt64(1<<20) == 0
			default:
				valid = memory && source.EmptyDir.SizeLimit == nil
			}
			if !valid {
				problems = append(problems, fmt.Errorf("role %s volume %s has an invalid source, mode or size", role, want.Name))
			}
		}
	}
	return errors.Join(problems...)
}

func layoutRequireWritten(pod, written corev1.PodSpec) error {
	roles := func(spec corev1.PodSpec) *corev1.Container {
		at := slices.IndexFunc(spec.Containers, func(c corev1.Container) bool { return c.Name == runtime.IssuePodContainer })
		if at < 0 {
			return nil
		}
		return &spec.Containers[at]
	}
	got, want := roles(pod), roles(written)
	if got == nil || want == nil {
		return fmt.Errorf("no %s container in the pod or its written template", runtime.IssuePodContainer)
	}
	var problems []error
	if got.Image != want.Image || !slices.Equal(got.Command, want.Command) || !slices.Equal(got.Args, want.Args) {
		problems = append(problems, fmt.Errorf("the roles container runs %s with %q %q; its written template runs %s with %q %q",
			got.Image, got.Command, got.Args, want.Image, want.Command, want.Args))
	}
	writtenVolumes := make(map[string]corev1.Volume, len(written.Volumes))
	for _, volume := range written.Volumes {
		writtenVolumes[volume.Name] = volume
	}
	podVolumes := make(map[string]corev1.Volume, len(pod.Volumes))
	for _, volume := range pod.Volumes {
		podVolumes[volume.Name] = volume
	}
	mounts := func(container *corev1.Container) ([]byte, error) {
		list := make([]corev1.VolumeMount, 0, len(container.VolumeMounts))
		for _, m := range container.VolumeMounts {
			list = append(list, layoutMountDefaulted(m))
		}
		return json.Marshal(list)
	}
	gotMounts, gotErr := mounts(got)
	wantMounts, wantErr := mounts(want)
	if err := errors.Join(gotErr, wantErr); err != nil {
		return err
	}
	if !bytes.Equal(gotMounts, wantMounts) {
		problems = append(problems, fmt.Errorf("the roles container mounts %s; its written template mounts %s", gotMounts, wantMounts))
	}
	for _, m := range want.VolumeMounts {
		wantVolume, gotVolume := layoutDefaulted(writtenVolumes[m.Name]), layoutDefaulted(podVolumes[m.Name])
		if wantVolume.PersistentVolumeClaim != nil || wantVolume.Ephemeral != nil {
			if layoutVolumeKind(gotVolume.VolumeSource) != layoutVolumeKind(wantVolume.VolumeSource) {
				problems = append(problems, fmt.Errorf("volume %s is a %s; its written template has a %s", m.Name,
					layoutVolumeKind(gotVolume.VolumeSource), layoutVolumeKind(wantVolume.VolumeSource)))
			}
			continue
		}
		wantJSON, wantErr := json.Marshal(wantVolume)
		gotJSON, gotErr := json.Marshal(gotVolume)
		if err := errors.Join(wantErr, gotErr); err != nil {
			return err
		}
		if !bytes.Equal(gotJSON, wantJSON) {
			problems = append(problems, fmt.Errorf("volume %s is %s; its written template has %s", m.Name, gotJSON, wantJSON))
		}
	}
	return errors.Join(problems...)
}

func layoutMountDefaulted(m corev1.VolumeMount) corev1.VolumeMount {
	m = *m.DeepCopy()
	if m.MountPropagation == nil {
		none := corev1.MountPropagationNone
		m.MountPropagation = &none
	}
	if m.RecursiveReadOnly == nil {
		disabled := corev1.RecursiveReadOnlyDisabled
		m.RecursiveReadOnly = &disabled
	}
	return m
}

func layoutDefaulted(volume corev1.Volume) corev1.Volume {
	volume = *volume.DeepCopy()
	if secret := volume.Secret; secret != nil && secret.DefaultMode == nil {
		mode := corev1.SecretVolumeSourceDefaultMode
		secret.DefaultMode = &mode
	}
	if configMap := volume.ConfigMap; configMap != nil && configMap.DefaultMode == nil {
		mode := corev1.ConfigMapVolumeSourceDefaultMode
		configMap.DefaultMode = &mode
	}
	if projected := volume.Projected; projected != nil {
		if projected.DefaultMode == nil {
			mode := corev1.ProjectedVolumeSourceDefaultMode
			projected.DefaultMode = &mode
		}
		for _, source := range projected.Sources {
			if token := source.ServiceAccountToken; token != nil && token.ExpirationSeconds == nil {
				hour := int64(3600)
				token.ExpirationSeconds = &hour
			}
		}
	}
	return volume
}

func layoutVolumeKind(source corev1.VolumeSource) string {
	raw, err := json.Marshal(source)
	var fields map[string]json.RawMessage
	if err = errors.Join(err, json.Unmarshal(raw, &fields)); err != nil {
		return "unreadable source"
	}
	return strings.Join(slices.Sorted(maps.Keys(fields)), ",")
}

func layoutOlderSecret(secret *corev1.SecretVolumeSource) bool {
	return secret != nil && secret.SecretName != "" && len(secret.Items) > 0 &&
		secret.DefaultMode != nil && *secret.DefaultMode == 0o440 &&
		(secret.Optional == nil || !*secret.Optional) &&
		!slices.ContainsFunc(secret.Items, func(item corev1.KeyToPath) bool { return item.Mode != nil && *item.Mode != 0o440 })
}

func layoutOlderGHItem(item corev1.KeyToPath) bool {
	switch item.Key {
	case sandbox.GitHubPairsKey:
		return item.Path == ghconfig.PairsFile
	case sandbox.PrepushRepositoriesKey:
		return item.Path == ghconfig.PrepushRepositoriesFile
	}
	if dir, ok := strings.CutSuffix(item.Path, "/"+ghconfig.HostsFile); ok {
		return item.Key == sandbox.GitHubHostsKey(dir)
	}
	if dir, ok := strings.CutSuffix(item.Path, "/"+ghconfig.ConfigFile); ok {
		return item.Key == sandbox.GitHubConfigKey(dir)
	}
	return false
}

func layoutOlderGHPaired(items []corev1.KeyToPath) bool {
	hosts, configs := map[string]bool{}, map[string]bool{}
	for _, item := range items {
		if dir, ok := strings.CutSuffix(item.Path, "/"+ghconfig.HostsFile); ok {
			hosts[dir] = true
		}
		if dir, ok := strings.CutSuffix(item.Path, "/"+ghconfig.ConfigFile); ok {
			configs[dir] = true
		}
	}
	return len(hosts) > 0 && maps.Equal(hosts, configs)
}

const (
	layoutTestOlderImage   = "registry.invalid/legion-worker@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	layoutTestCurrentImage = "registry.invalid/legion-worker@sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

func layoutHeadSlotsSpec() corev1.PodSpec {
	mode := int32(0o440)
	return corev1.PodSpec{
		Containers: []corev1.Container{{
			Name:    runtime.IssuePodContainer,
			Image:   layoutTestOlderImage,
			Command: []string{"/opt/legion/bin/legion", "launcher", "--roles-dir", sandbox.RolesDir, "--role", "architect", "--role", "implementer", "--stop-grace", "30s"},
			VolumeMounts: []corev1.VolumeMount{
				{Name: "issue", MountPath: "/legion"},
				{Name: layoutRoleRuntimeVolume, MountPath: sandbox.RolesDir},
				{Name: "role-homes", MountPath: sandbox.RoleHomesDir},
				{Name: layoutRoleBrokerKeysVolume, MountPath: sandbox.RolesDir + "/.broker-keys"},
				{Name: layoutRoleSecretsVolume, MountPath: sandbox.RolesDir + "/.credentials", ReadOnly: true},
			},
		}},
		Volumes: []corev1.Volume{
			{Name: "issue", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
			{Name: "role-homes", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
			{Name: layoutRoleRuntimeVolume, VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{Medium: corev1.StorageMediumMemory}}},
			{Name: layoutRoleSecretsVolume, VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{DefaultMode: &mode, Sources: []corev1.VolumeProjection{
				{Secret: &corev1.SecretProjection{LocalObjectReference: corev1.LocalObjectReference{Name: "legion-a-1-architect-boot"}, Items: []corev1.KeyToPath{
					{Key: "LAUNCHER_TOKEN", Path: "architect/launcher/LAUNCHER_TOKEN"},
				}}},
				{Secret: &corev1.SecretProjection{LocalObjectReference: corev1.LocalObjectReference{Name: "legion-a-1-implementer-boot"}, Items: []corev1.KeyToPath{
					{Key: "LAUNCHER_TOKEN", Path: "implementer/launcher/LAUNCHER_TOKEN"},
					{Key: sandbox.GitHubHostsKey("octocat"), Path: "implementer/gh/octocat/hosts.yml"},
					{Key: sandbox.GitHubConfigKey("octocat"), Path: "implementer/gh/octocat/config.yml"},
					{Key: sandbox.GitHubPairsKey, Path: "implementer/gh/renames.txt"},
					{Key: sandbox.PrepushRepositoriesKey, Path: "implementer/gh/prepush-repositories.txt"},
				}}},
			}}}},
			{Name: layoutRoleBrokerKeysVolume, VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{
				Medium: corev1.StorageMediumMemory, SizeLimit: resource.NewQuantity(2<<20, resource.BinarySI),
			}}},
		},
	}
}

func layoutWantOlderSlotsSpec() corev1.PodSpec {
	mode := int32(0o440)
	memory := func() corev1.VolumeSource {
		return corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{Medium: corev1.StorageMediumMemory}}
	}
	key := func() corev1.VolumeSource {
		return corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{Medium: corev1.StorageMediumMemory, SizeLimit: resource.NewQuantity(1<<20, resource.BinarySI)}}
	}
	token := func(secret string) corev1.VolumeSource {
		return corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: secret, DefaultMode: &mode,
			Items: []corev1.KeyToPath{{Key: "LAUNCHER_TOKEN", Path: "LAUNCHER_TOKEN"}}}}
	}
	return corev1.PodSpec{
		Containers: []corev1.Container{{
			Name:    runtime.IssuePodContainer,
			Image:   layoutTestOlderImage,
			Command: []string{"/opt/legion/bin/legion", "launcher", "--roles-dir", sandbox.RolesDir, "--role", "architect", "--role", "implementer", "--stop-grace", "30s"},
			VolumeMounts: []corev1.VolumeMount{
				{Name: "issue", MountPath: "/legion"},
				{Name: "launcher-architect", MountPath: "/var/run/legion/roles/architect/launcher", ReadOnly: true},
				{Name: "gh-architect", MountPath: "/var/run/legion/roles/architect/gh", ReadOnly: true},
				{Name: "private-architect", MountPath: "/var/run/legion/roles/architect/private"},
				{Name: "state-architect", MountPath: "/var/run/legion/roles/architect/state"},
				{Name: "agent-secrets-key-architect", MountPath: "/var/run/legion/roles/architect/agent-secrets"},
				{Name: "launcher-implementer", MountPath: "/var/run/legion/roles/implementer/launcher", ReadOnly: true},
				{Name: "gh-implementer", MountPath: "/var/run/legion/roles/implementer/gh", ReadOnly: true},
				{Name: "private-implementer", MountPath: "/var/run/legion/roles/implementer/private"},
				{Name: "state-implementer", MountPath: "/var/run/legion/roles/implementer/state"},
				{Name: "agent-secrets-key-implementer", MountPath: "/var/run/legion/roles/implementer/agent-secrets"},
				{Name: "role-homes", MountPath: "/var/run/legion/roles/.homes"},
			},
		}},
		Volumes: []corev1.Volume{
			{Name: "issue", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
			{Name: "launcher-architect", VolumeSource: token("legion-a-1-architect-boot")},
			{Name: "private-architect", VolumeSource: memory()},
			{Name: "state-architect", VolumeSource: memory()},
			{Name: "gh-architect", VolumeSource: memory()},
			{Name: "launcher-implementer", VolumeSource: token("legion-a-1-implementer-boot")},
			{Name: "private-implementer", VolumeSource: memory()},
			{Name: "state-implementer", VolumeSource: memory()},
			{Name: "gh-implementer", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "legion-a-1-implementer-boot", DefaultMode: &mode,
				Items: []corev1.KeyToPath{
					{Key: sandbox.GitHubHostsKey("octocat"), Path: "octocat/hosts.yml"},
					{Key: sandbox.GitHubConfigKey("octocat"), Path: "octocat/config.yml"},
					{Key: sandbox.GitHubPairsKey, Path: "renames.txt"},
					{Key: sandbox.PrepushRepositoriesKey, Path: "prepush-repositories.txt"},
				}}}},
			{Name: "role-homes", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
			{Name: "agent-secrets-key-architect", VolumeSource: key()},
			{Name: "agent-secrets-key-implementer", VolumeSource: key()},
		},
	}
}

func layoutSandboxBody(t *testing.T, spec corev1.PodSpec) []byte {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"apiVersion": "agents.x-k8s.io/v1beta1", "kind": "Sandbox",
		"metadata": map[string]any{"name": "legion-a-1", "annotations": map[string]string{"legion.dev/kept": "yes"}},
		"spec":     map[string]any{"operatingMode": "Running", "podTemplate": map[string]any{"metadata": map[string]any{"labels": map[string]string{"legion.dev/issue": "a-1"}}, "spec": spec}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func layoutSameJSON(t *testing.T, what string, got, want any) {
	t.Helper()
	gotJSON, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	wantJSON, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotJSON, wantJSON) {
		t.Fatalf("%s:\n got %s\nwant %s", what, gotJSON, wantJSON)
	}
}

type layoutSandboxRead struct {
	Metadata json.RawMessage `json:"metadata"`
	Spec     struct {
		OperatingMode string `json:"operatingMode"`
		PodTemplate   struct {
			Metadata json.RawMessage `json:"metadata"`
			Spec     corev1.PodSpec  `json:"spec"`
		} `json:"podTemplate"`
	} `json:"spec"`
}

func TestLayoutOlderSlotsWriteTheOlderImagesSlotLayout(t *testing.T) {
	t.Parallel()
	head := layoutHeadSlotsSpec()
	if err := layoutRequireOlderSlots(head, true, "legion-a-1"); err == nil {
		t.Fatal("the older-slot check passed the head daemon's shared layout")
	}
	body := layoutSandboxBody(t, head)
	rewritten, err := layoutOlderSlotsSandbox(body, layoutTestOlderImage)
	if err != nil {
		t.Fatal(err)
	}
	var before, after layoutSandboxRead
	if err := errors.Join(json.Unmarshal(body, &before), json.Unmarshal(rewritten, &after)); err != nil {
		t.Fatal(err)
	}
	layoutSameJSON(t, "the rewritten pod spec", after.Spec.PodTemplate.Spec, layoutWantOlderSlotsSpec())
	if !bytes.Equal(before.Metadata, after.Metadata) || !bytes.Equal(before.Spec.PodTemplate.Metadata, after.Spec.PodTemplate.Metadata) ||
		after.Spec.OperatingMode != "Running" {
		t.Fatalf("the rewrite changed more than the pod spec: %s", rewritten)
	}
	if err := layoutRequireOlderSlots(after.Spec.PodTemplate.Spec, true, "legion-a-1"); err != nil {
		t.Fatalf("the older-slot check refused the rewritten spec: %v", err)
	}
	incomplete := layoutWantOlderSlotsSpec()
	incomplete.Containers[0].VolumeMounts = slices.DeleteFunc(incomplete.Containers[0].VolumeMounts,
		func(m corev1.VolumeMount) bool { return m.Name == "gh-implementer" })
	if err := layoutRequireOlderSlots(incomplete, true, "legion-a-1"); err == nil || !strings.Contains(err.Error(), "gh-implementer") {
		t.Fatalf("the older-slot check accepted a role without its GitHub mount: %v", err)
	}
	wrongLimit := layoutWantOlderSlotsSpec()
	for i := range wrongLimit.Volumes {
		if wrongLimit.Volumes[i].Name == "agent-secrets-key-implementer" {
			wrongLimit.Volumes[i].EmptyDir.SizeLimit = resource.NewQuantity(2<<20, resource.BinarySI)
		}
	}
	if err := layoutRequireOlderSlots(wrongLimit, true, "legion-a-1"); err == nil || !strings.Contains(err.Error(), "agent-secrets-key-implementer") {
		t.Fatalf("the older-slot check accepted the wrong broker key size: %v", err)
	}
	moved := layoutWantOlderSlotsSpec()
	for i := range moved.Volumes {
		if moved.Volumes[i].Name == "gh-implementer" {
			moved.Volumes[i].Secret.Items[2].Path = "octocat/" + ghconfig.PairsFile
		}
	}
	if err := layoutRequireOlderSlots(moved, true, "legion-a-1"); err == nil || !strings.Contains(err.Error(), "gh-implementer") {
		t.Fatalf("the older-slot check accepted a GitHub item away from its key's path: %v", err)
	}
	foreign := layoutWantOlderSlotsSpec()
	for i := range foreign.Volumes {
		if foreign.Volumes[i].Name == "launcher-implementer" {
			foreign.Volumes[i].Secret.SecretName = "legion-a-1-architect-boot"
		}
	}
	if err := layoutRequireOlderSlots(foreign, true, "legion-a-1"); err == nil || !strings.Contains(err.Error(), "launcher-implementer") {
		t.Fatalf("the older-slot check accepted another role's launcher Secret: %v", err)
	}
	unpaired := layoutWantOlderSlotsSpec()
	for i := range unpaired.Volumes {
		if unpaired.Volumes[i].Name == "gh-implementer" {
			unpaired.Volumes[i].Secret.Items = slices.Delete(unpaired.Volumes[i].Secret.Items, 1, 2)
		}
	}
	if err := layoutRequireOlderSlots(unpaired, true, "legion-a-1"); err == nil || !strings.Contains(err.Error(), "gh-implementer") {
		t.Fatalf("the older-slot check accepted an owner without its config.yml: %v", err)
	}
	rolesDir := layoutWantOlderSlotsSpec()
	rolesDir.Containers[0].Command[3] = "/var/run/legion/other"
	if err := layoutRequireOlderSlots(rolesDir, true, "legion-a-1"); err == nil || !strings.Contains(err.Error(), "--roles-dir") {
		t.Fatalf("the older-slot check accepted another roles directory: %v", err)
	}
	homes := layoutWantOlderSlotsSpec()
	homes.Containers[0].VolumeMounts = slices.DeleteFunc(homes.Containers[0].VolumeMounts,
		func(m corev1.VolumeMount) bool { return m.Name == layoutRoleHomesVolume })
	if err := layoutRequireOlderSlots(homes, true, "legion-a-1"); err == nil || !strings.Contains(err.Error(), layoutRoleHomesVolume) {
		t.Fatalf("the older-slot check accepted a pod without its role homes: %v", err)
	}
	elsewhere := layoutWantOlderSlotsSpec()
	for i := range elsewhere.Volumes {
		if elsewhere.Volumes[i].Secret != nil {
			elsewhere.Volumes[i].Secret.SecretName = strings.Replace(elsewhere.Volumes[i].Secret.SecretName, "legion-a-1-", "legion-b-1-", 1)
		}
	}
	if err := layoutRequireOlderSlots(elsewhere, true, "legion-a-1"); err == nil || !strings.Contains(err.Error(), "launcher-implementer") {
		t.Fatalf("the older-slot check accepted another Sandbox's launcher Secret: %v", err)
	}
	current := layoutHeadSlotsSpec()
	current.Containers[0].Image = layoutTestCurrentImage
	currentBody := layoutSandboxBody(t, current)
	if got, err := layoutOlderSlotsSandbox(currentBody, layoutTestOlderImage); err != nil || !bytes.Equal(got, currentBody) {
		t.Fatalf("the rewrite changed a template of another image: %v", err)
	}
	missing := layoutHeadSlotsSpec()
	missing.Containers[0].Command = append(missing.Containers[0].Command, "--role", "tester")
	beforeError := missing.DeepCopy()
	if _, err := layoutOlderSlots(&missing, layoutTestOlderImage); err == nil || !strings.Contains(err.Error(), "no launcher token for tester") {
		t.Fatalf("a role the projection does not hold: %v", err)
	}
	layoutSameJSON(t, "a pod whose rewrite was refused", missing, *beforeError)
}

func TestLayoutOlderSlotsTransportRewritesOnlySandboxTemplates(t *testing.T) {
	t.Parallel()
	var last *http.Request
	var lastBody []byte
	status := http.StatusOK
	written := &layoutOlderTemplates{}
	transport := layoutOlderSlotsTransport{roundTripFunc(func(req *http.Request) (*http.Response, error) {
		body, err := io.ReadAll(req.Body)
		if err = errors.Join(err, req.Body.Close()); err != nil {
			return nil, err
		}
		last, lastBody = req, body
		return &http.Response{StatusCode: status, Body: http.NoBody}, nil
	}), layoutTestOlderImage, written}
	send := func(method, path, contentType string, body []byte) []byte {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, "https://kind.invalid"+path, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", contentType)
		response, err := transport.RoundTrip(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		_ = response.Body.Close()
		if last.ContentLength != int64(len(lastBody)) {
			t.Fatalf("%s %s sent ContentLength %d for %d bytes", method, path, last.ContentLength, len(lastBody))
		}
		if last.GetBody == nil {
			t.Fatalf("%s %s lost GetBody", method, path)
		}
		replay, err := last.GetBody()
		if err != nil {
			t.Fatal(err)
		}
		replayed, err := io.ReadAll(replay)
		if err = errors.Join(err, replay.Close()); err != nil || !bytes.Equal(lastBody, replayed) {
			t.Fatalf("%s %s replay differs from what was sent: %v", method, path, err)
		}
		return lastBody
	}
	const sandboxes = "/apis/agents.x-k8s.io/v1beta1/namespaces/legion/sandboxes"

	var created layoutSandboxRead
	if err := json.Unmarshal(send(http.MethodPost, sandboxes, "application/json", layoutSandboxBody(t, layoutHeadSlotsSpec())), &created); err != nil {
		t.Fatal(err)
	}
	layoutSameJSON(t, "the created Sandbox's pod spec", created.Spec.PodTemplate.Spec, layoutWantOlderSlotsSpec())
	if pod, ok := written.pod("legion", "legion-a-1"); !ok {
		t.Fatal("the created Sandbox's written template was not recorded")
	} else {
		layoutSameJSON(t, "the created Sandbox's recorded pod spec", pod, layoutWantOlderSlotsSpec())
	}

	template, err := json.Marshal(map[string]any{"metadata": map[string]any{}, "spec": layoutHeadSlotsSpec()})
	if err != nil {
		t.Fatal(err)
	}
	patch, err := json.Marshal([]map[string]any{
		{"op": "test", "path": "/metadata/uid", "value": "uid-1"},
		{"op": "add", "path": "/spec/podTemplate", "value": json.RawMessage(template)},
	})
	if err != nil {
		t.Fatal(err)
	}
	var ops []struct {
		Op    string          `json:"op"`
		Path  string          `json:"path"`
		Value json.RawMessage `json:"value"`
	}
	if err := json.Unmarshal(send(http.MethodPatch, sandboxes+"/legion-c-1", string(types.JSONPatchType), patch), &ops); err != nil {
		t.Fatal(err)
	}
	var patched struct {
		Spec corev1.PodSpec `json:"spec"`
	}
	if len(ops) != 2 || ops[0].Op != "test" || ops[0].Path != "/metadata/uid" || string(ops[0].Value) != `"uid-1"` ||
		ops[1].Op != "add" || ops[1].Path != "/spec/podTemplate" || json.Unmarshal(ops[1].Value, &patched) != nil {
		t.Fatalf("the patched operations: %+v", ops)
	}
	layoutSameJSON(t, "the patched template's pod spec", patched.Spec, layoutWantOlderSlotsSpec())
	if pod, ok := written.pod("legion", "legion-c-1"); !ok {
		t.Fatal("the patched Sandbox's written template was not recorded")
	} else {
		layoutSameJSON(t, "the patched Sandbox's recorded pod spec", pod, layoutWantOlderSlotsSpec())
	}

	untouched := layoutSandboxBody(t, layoutHeadSlotsSpec())
	for _, request := range []struct{ method, path, contentType string }{
		{http.MethodPatch, sandboxes + "/legion-a-1", string(types.MergePatchType)},
		{http.MethodPost, "/api/v1/namespaces/legion/secrets", "application/json"},
		{http.MethodPost, "/apis/other.example/v1/namespaces/legion/sandboxes", "application/json"},
		{http.MethodPut, sandboxes + "/legion-a-1", "application/json"},
	} {
		if got := send(request.method, request.path, request.contentType, untouched); !bytes.Equal(got, untouched) {
			t.Fatalf("%s %s %s changed its body", request.method, request.path, request.contentType)
		}
	}
	for _, patch := range []string{
		`[ {"op":"test","path":"/spec/podTemplate","value":null} ]`,
		`[ {"op":"remove","path":"/spec/podTemplate"} ]`,
		`[ {"op":"replace","path":"/spec/operatingMode","value":"Running"} ]`,
	} {
		if got := send(http.MethodPatch, sandboxes+"/legion-a-1", string(types.JSONPatchType), []byte(patch)); string(got) != patch {
			t.Fatalf("a patch that writes no pod template changed: %s", got)
		}
	}
	if got := send(http.MethodPatch, sandboxes+"/legion-a-1/status", string(types.JSONPatchType), patch); !bytes.Equal(got, patch) {
		t.Fatal("the Sandbox status request changed")
	}
	other := layoutHeadSlotsSpec()
	other.Containers[0].Image = layoutTestCurrentImage
	otherBody := layoutSandboxBody(t, other)
	if got := send(http.MethodPost, sandboxes, "application/json", otherBody); !bytes.Equal(got, otherBody) {
		t.Fatal("a Sandbox of another image changed")
	}
	controller := corev1.PodSpec{Containers: []corev1.Container{{Name: "controller", Command: []string{"legion", "launcher", "--role", "controller"}}}}
	cache := append([]byte(" "), layoutSandboxBody(t, controller)...)
	if got := send(http.MethodPost, sandboxes, "application/json", cache); !bytes.Equal(got, cache) {
		t.Fatal("a Sandbox with no shared projection changed")
	}
	status = http.StatusConflict
	send(http.MethodPatch, sandboxes+"/legion-d-1", string(types.JSONPatchType), patch)
	if _, ok := written.pod("legion", "legion-d-1"); ok {
		t.Fatal("a write the API refused was recorded")
	}
	if got := slices.Sorted(maps.Keys(written.pods)); !slices.Equal(got, []string{"legion/legion-a-1", "legion/legion-c-1"}) {
		t.Fatalf("recorded templates %q; want only the two rewritten writes", got)
	}
	if pod, _ := written.pod("legion", "legion-a-1"); !bytes.Equal(layoutMustJSON(t, pod), layoutMustJSON(t, layoutWantOlderSlotsSpec())) {
		t.Fatal("a Sandbox write that was not rewritten replaced the recorded template")
	}
}

func layoutMustJSON(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestLayoutOlderSlotsLivePodMatchesItsWrittenTemplate(t *testing.T) {
	t.Parallel()
	volume := func(pod *corev1.PodSpec, name string) *corev1.Volume {
		t.Helper()
		at := slices.IndexFunc(pod.Volumes, func(v corev1.Volume) bool { return v.Name == name })
		if at < 0 {
			t.Fatalf("no volume %s", name)
		}
		return &pod.Volumes[at]
	}
	mount := func(pod *corev1.PodSpec, name string) *corev1.VolumeMount {
		t.Helper()
		at := slices.IndexFunc(pod.Containers[0].VolumeMounts, func(m corev1.VolumeMount) bool { return m.Name == name })
		if at < 0 {
			t.Fatalf("no mount %s", name)
		}
		return &pod.Containers[0].VolumeMounts[at]
	}
	written := layoutWantOlderSlotsSpec()
	written.Volumes = append(written.Volumes,
		corev1.Volume{Name: "config", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "legion-config"}}},
		corev1.Volume{Name: "agent-secrets-token", VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{
			Sources: []corev1.VolumeProjection{{ServiceAccountToken: &corev1.ServiceAccountTokenProjection{Audience: "agent-secrets.example", Path: "token"}}},
		}}},
		corev1.Volume{Name: "workspace", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "legion-a-1-workspace"}}})
	written.Containers[0].VolumeMounts = append(written.Containers[0].VolumeMounts,
		corev1.VolumeMount{Name: "config", MountPath: "/etc/legion", ReadOnly: true},
		corev1.VolumeMount{Name: "agent-secrets-token", MountPath: "/var/run/legion/agent-secrets-token", ReadOnly: true},
		corev1.VolumeMount{Name: "workspace", MountPath: "/workspace"})
	live := func() corev1.PodSpec {
		pod := *written.DeepCopy()
		secretMode, projectedMode, hour := corev1.SecretVolumeSourceDefaultMode, corev1.ProjectedVolumeSourceDefaultMode, int64(3600)
		volume(&pod, "config").Secret.DefaultMode = &secretMode
		token := volume(&pod, "agent-secrets-token").Projected
		token.DefaultMode = &projectedMode
		token.Sources[0].ServiceAccountToken.ExpirationSeconds = &hour
		volume(&pod, "workspace").PersistentVolumeClaim.ClaimName = "workspace-legion-a-1"
		none, disabled := corev1.MountPropagationNone, corev1.RecursiveReadOnlyDisabled
		workspace := mount(&pod, "workspace")
		workspace.MountPropagation, workspace.RecursiveReadOnly = &none, &disabled
		return pod
	}
	if err := layoutRequireWritten(live(), written); err != nil {
		t.Fatalf("a pod that runs its written template, with the API server's defaults, the claim the controller binds and mounts that name what an unset propagation means: %v", err)
	}
	for _, tc := range []struct {
		name   string
		change func(*corev1.PodSpec)
		want   string
	}{
		{"an empty GitHub volume", func(pod *corev1.PodSpec) {
			volume(pod, "gh-implementer").VolumeSource = corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{Medium: corev1.StorageMediumMemory}}
		}, "gh-implementer"},
		{"an owner left out", func(pod *corev1.PodSpec) {
			secret := volume(pod, "gh-implementer").Secret
			secret.Items = slices.DeleteFunc(secret.Items, func(item corev1.KeyToPath) bool { return strings.HasPrefix(item.Path, "octocat/") })
		}, "gh-implementer"},
		{"role homes in memory", func(pod *corev1.PodSpec) {
			volume(pod, layoutRoleHomesVolume).EmptyDir.Medium = corev1.StorageMediumMemory
		}, layoutRoleHomesVolume},
		{"a broker key mount left out", func(pod *corev1.PodSpec) {
			pod.Containers[0].VolumeMounts = slices.DeleteFunc(pod.Containers[0].VolumeMounts,
				func(m corev1.VolumeMount) bool { return m.Name == "agent-secrets-key-implementer" })
		}, "agent-secrets-key-implementer"},
		{"a role's mounts left out", func(pod *corev1.PodSpec) {
			pod.Containers[0].VolumeMounts = slices.DeleteFunc(pod.Containers[0].VolumeMounts,
				func(m corev1.VolumeMount) bool { return strings.HasSuffix(m.Name, "-architect") })
		}, "launcher-architect"},
		{"a role argument left out", func(pod *corev1.PodSpec) {
			pod.Containers[0].Command = slices.Delete(pod.Containers[0].Command, 4, 6)
		}, "runs"},
		{"another image", func(pod *corev1.PodSpec) {
			pod.Containers[0].Image = layoutTestCurrentImage
		}, "runs"},
		{"another kind of config volume", func(pod *corev1.PodSpec) {
			volume(pod, "config").VolumeSource = corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: "legion-config"}}}
		}, "config"},
		{"a broker token for another audience", func(pod *corev1.PodSpec) {
			volume(pod, "agent-secrets-token").Projected.Sources[0].ServiceAccountToken.Audience = "elsewhere.example"
		}, "agent-secrets-token"},
		{"an injected service-account token", func(pod *corev1.PodSpec) {
			pod.Volumes = append(pod.Volumes, corev1.Volume{Name: "kube-api-access-x1", VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{}}})
			pod.Containers[0].VolumeMounts = append(pod.Containers[0].VolumeMounts,
				corev1.VolumeMount{Name: "kube-api-access-x1", MountPath: "/var/run/secrets/kubernetes.io/serviceaccount", ReadOnly: true})
		}, "kube-api-access-x1"},
		{"a workspace in memory", func(pod *corev1.PodSpec) {
			volume(pod, "workspace").VolumeSource = corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{Medium: corev1.StorageMediumMemory}}
		}, "workspace"},
		{"a mount that takes the host's mounts", func(pod *corev1.PodSpec) {
			host := corev1.MountPropagationHostToContainer
			mount(pod, "workspace").MountPropagation = &host
		}, "HostToContainer"},
	} {
		pod := live()
		tc.change(&pod)
		if err := layoutRequireWritten(pod, written); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
}

func TestLayoutLeakCheckDigestFollowsTheImagesPin(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cfg, err := config.LoadForValidation(writeBurstableLiveConfig(t, dir, "LAYOUT", "192.0.2.10", layoutTestCurrentImage,
		filepath.Join(dir, "kubeconfig"), "kind-layout", ""), nil)
	if err != nil {
		t.Fatal(err)
	}
	api := serveLiveLeakCheck(t)
	served := map[string]string{}
	for _, image := range []string{layoutTestOlderImage, layoutTestCurrentImage} {
		tag := layoutLeakCheckTag(image, layoutTestOlderImage)
		setting, err := liveLeakCheckSettingAt(tag)
		if err != nil {
			t.Fatal(err)
		}
		opts, err := burstableLiveOptions(cfg, setting, api, quietLogger(), ghrepo.MustParse("octocat/Hello-World"))
		if err != nil {
			t.Fatal(err)
		}
		if opts.LeakCheck == nil {
			t.Fatalf("the boot on %s has no leak-check reader for the setting %+v", image, opts.LeakCheckSetting)
		}
		check, err := opts.LeakCheck.Get(context.Background(), tag)
		if err != nil {
			t.Fatalf("the boot on %s reads the check at its pin %s: %v", image, tag, err)
		}
		if told := opts.LeakCheckSetting.ManifestSHA256; told != check.ManifestSHA256 {
			t.Errorf("the boot on %s reads the check at its pin %s under the digest %s, but tells the role %s", image, tag, check.ManifestSHA256, told)
		}
		served[tag] = check.ManifestSHA256
	}
	head, err := liveLeakCheckSetting()
	if err != nil {
		t.Fatal(err)
	}
	if len(served) != 2 || head.ManifestSHA256 != served[ghroute.ReadsProvenCheckTag] || head.ManifestSHA256 == served[layoutOlderLeakCheckTag] {
		t.Fatalf("the pins are served %v, and burstableLiveRuntime's default tells %s; want the head pin's digest, which differs from the older pin's",
			served, head.ManifestSHA256)
	}
}
