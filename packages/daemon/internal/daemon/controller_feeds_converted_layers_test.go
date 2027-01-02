package daemon

import (
	"context"
	"fmt"
	"reflect"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/taskway"
)

var convertedCapabilities = []reflect.Type{
	reflect.TypeFor[taskway.Launcher](),
	reflect.TypeFor[runtime.IssuePodRoles](),
	reflect.TypeFor[runtime.IssuePodDeleter](),
	reflect.TypeFor[runtime.ProjectPods](),
	reflect.TypeFor[runtime.IssueSuspender](),
	reflect.TypeFor[runtime.ActReader](),
	reflect.TypeFor[runtime.CallerSource](),
	reflect.TypeFor[runtime.GatewayClassWriter](),
	reflect.TypeFor[runtime.IssuePodDriftReader](),
	reflect.TypeFor[runtime.IssuePodPrograms](),
	reflect.TypeFor[runtime.IssuePodReader](),
	reflect.TypeFor[runtime.IssuePodReplacer](),
	reflect.TypeFor[runtime.IssuePodReviewCommits](),
	reflect.TypeFor[runtime.IssuePodSHA256ReviewHeads](),
	reflect.TypeFor[runtime.IssuePodSlots](),
	reflect.TypeFor[runtime.IssueSuspenderWithReceipt](),
	reflect.TypeFor[runtime.IssueVolumeReader](),
	reflect.TypeFor[runtime.IssueVolumeRecoveryReader](),
	reflect.TypeFor[runtime.LaunchConfirmer](),
	reflect.TypeFor[runtime.MemoryKillReportWaiter](),
	reflect.TypeFor[runtime.NativeTaskScopeEndReader](),
	reflect.TypeFor[runtime.PaneDataDirsNamer](),
	reflect.TypeFor[runtime.PaneUserHelloChecker](),
	reflect.TypeFor[runtime.PlanSlotsDrift](),
	reflect.TypeFor[runtime.PodWorkspaceReader](),
	reflect.TypeFor[runtime.PreparedTaskPodReader](),
	reflect.TypeFor[runtime.RepositoryCacheGate](),
	reflect.TypeFor[runtime.RepositoryCacheNotifier](),
	reflect.TypeFor[runtime.RepositoryCacheSweeper](),
	reflect.TypeFor[runtime.TaskPodPlacement](),
	reflect.TypeFor[runtime.TaskProcessAbsenceVerifier](),
	reflect.TypeFor[runtime.TaskProcessFinder](),
	reflect.TypeFor[runtime.TaskScopeEndReader](),
	reflect.TypeFor[runtime.TaskScopeStopper](),
	reflect.TypeFor[runtime.TaskScopeTracker](),
	reflect.TypeFor[runtime.UnansweredReportReader](),
	reflect.TypeFor[runtime.UnsentReportReader](),
}

type convertedLayers struct {
	runtime.Runtime
	taskway.Launcher
}

type convertedWithRoles struct {
	convertedLayers
	runtime.IssuePodRoles
}

type convertedWithDeleter struct {
	convertedLayers
	runtime.IssuePodDeleter
}

type convertedWithPods struct {
	convertedLayers
	runtime.ProjectPods
}

type convertedWithRolesDeleter struct {
	convertedLayers
	runtime.IssuePodRoles
	runtime.IssuePodDeleter
}

type convertedWithRolesPods struct {
	convertedLayers
	runtime.IssuePodRoles
	runtime.ProjectPods
}

type convertedWithDeleterPods struct {
	convertedLayers
	runtime.IssuePodDeleter
	runtime.ProjectPods
}

type convertedWithAll struct {
	convertedLayers
	runtime.IssuePodRoles
	runtime.IssuePodDeleter
	runtime.ProjectPods
}

var (
	_ runtime.IssuePodRoles   = (*convertedWithAll)(nil)
	_ runtime.IssuePodDeleter = (*convertedWithAll)(nil)
	_ runtime.ProjectPods     = (*convertedWithAll)(nil)
	_ taskway.Launcher        = (*convertedWithAll)(nil)
)

func convertedRuntimeFactory(project string, base runtime.Runtime, wraps []func(string, runtime.Runtime) runtime.Runtime) runtimeFactory {
	composed, err := composeConvertedRuntime(project, base, wraps)
	if err == nil {
		return fakeRuntime(composed, &built{}).runtime
	}
	return func(context.Context, *stream.Listener, string, appauth.Source, appauth.RoleApps,
		func(context.Context, string) (ghrepo.Repository, string, error), *store.Store, func() []ghrepo.Repository, func() bool) (runtime.Runtime, error) {
		return nil, err
	}
}

func composeConvertedRuntime(project string, base runtime.Runtime, wraps []func(string, runtime.Runtime) runtime.Runtime) (runtime.Runtime, error) {
	layers := []runtime.Runtime{base}
	current := base
	for _, wrap := range wraps {
		outer := wrap(project, current)
		if outer == current {
			continue
		}
		layers = append(layers, outer)
		composed, err := keepConvertedCapabilities(project, outer, layers)
		if err != nil {
			return nil, err
		}
		current = composed
	}
	return current, nil
}

func outermostLayer[T any](layers []runtime.Runtime) (T, bool) {
	for i := len(layers) - 1; i >= 0; i-- {
		if found, ok := layers[i].(T); ok {
			return found, true
		}
	}
	var none T
	return none, false
}

func keepConvertedCapabilities(project string, core runtime.Runtime, layers []runtime.Runtime) (runtime.Runtime, error) {
	composed, err := composeConvertedCapabilities(project, core, layers)
	if err != nil {
		return nil, err
	}
	for _, layer := range layers {
		for _, capability := range convertedCapabilities {
			if reflect.TypeOf(layer).Implements(capability) && !reflect.TypeOf(composed).Implements(capability) {
				return nil, fmt.Errorf("the runtime layer %T of %s offers %s, which its composed runtime %T would hide", layer, project, capability, composed)
			}
		}
	}
	return composed, nil
}

func composeConvertedCapabilities(project string, core runtime.Runtime, layers []runtime.Runtime) (runtime.Runtime, error) {
	launcher, ok := outermostLayer[taskway.Launcher](layers)
	if !ok {
		return nil, fmt.Errorf("no runtime layer of %s runs an agent program", project)
	}
	base := convertedLayers{Runtime: core, Launcher: launcher}
	roles, withRoles := outermostLayer[runtime.IssuePodRoles](layers)
	deleter, withDeleter := outermostLayer[runtime.IssuePodDeleter](layers)
	pods, withPods := outermostLayer[runtime.ProjectPods](layers)
	switch {
	case withRoles && withDeleter && withPods:
		return &convertedWithAll{base, roles, deleter, pods}, nil
	case withRoles && withDeleter:
		return &convertedWithRolesDeleter{base, roles, deleter}, nil
	case withRoles && withPods:
		return &convertedWithRolesPods{base, roles, pods}, nil
	case withDeleter && withPods:
		return &convertedWithDeleterPods{base, deleter, pods}, nil
	case withRoles:
		return &convertedWithRoles{base, roles}, nil
	case withDeleter:
		return &convertedWithDeleter{base, deleter}, nil
	case withPods:
		return &convertedWithPods{base, pods}, nil
	}
	return &base, nil
}
