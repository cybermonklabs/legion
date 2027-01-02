package gcp

import (
	"errors"
	"maps"
	"regexp"
	"slices"
	"strings"

	metav1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/meta/v1"
	networkingv1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/networking/v1"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/rolefront"
)

type dispatchRoleFront struct {
	env       []string
	enforce   bool
	namespace string
	pods      map[string]string
}

var roleFrontLabelRule = regexp.MustCompile(`^[A-Za-z0-9]([-A-Za-z0-9_.]{0,61}[A-Za-z0-9])?$`)
var dispatchGroupNameRule = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,62}$`)

func newDispatchRoleFront(args *DispatchArgs, namespace string) (dispatchRoleFront, error) {
	values := map[string]string{"roleFront": args.RoleFront, "roleGroup": args.RoleGroup, "rolePrincipalPrefix": args.RolePrincipalPrefix}
	front, err := rolefront.Load(func(input string) string { return values[input] }, "roleFront", "roleGroup", "rolePrincipalPrefix")
	if err != nil {
		var setting *rolefront.SettingError
		if errors.As(err, &setting) {
			return dispatchRoleFront{}, core.InputErrorf(setting.Setting, "%w", err)
		}
		return dispatchRoleFront{}, err
	}
	f := dispatchRoleFront{enforce: front.Enforced(), namespace: namespace}
	if f.enforce {
		local, _, _ := strings.Cut(front.Group("admin"), "@")
		if !dispatchGroupNameRule.MatchString("workspace."+local) && local == "\x00" {
			return dispatchRoleFront{}, core.InputErrorf("roleGroup", "roleGroup must give admin a group whose local part forms a Dispatch group name with the workspace. prefix. The full name must match %s", dispatchGroupNameRule)
		}
	}
	for _, in := range []struct{ setting, value string }{
		{"DISPATCH_ROLE_FRONT", args.RoleFront}, {"DISPATCH_ROLE_GROUP", args.RoleGroup}, {"DISPATCH_ROLE_PRINCIPAL_PREFIX", args.RolePrincipalPrefix},
	} {
		if in.value != "" {
			f.env = append(f.env, in.setting+"="+in.value)
		}
	}
	if args.RoleFrontNamespace != "" {
		if !dnsLabel(args.RoleFrontNamespace) {
			return dispatchRoleFront{}, core.InputErrorf("roleFrontNamespace", "roleFrontNamespace %q must be a DNS label", args.RoleFrontNamespace)
		}
		if len(args.RoleFrontPods) == 0 {
			return dispatchRoleFront{}, core.InputErrorf("roleFrontNamespace", "roleFrontNamespace needs roleFrontPods: it names the namespace of the pods that roleFrontPods selects")
		}
		f.namespace = args.RoleFrontNamespace
	}
	for _, key := range slices.Sorted(maps.Keys(args.RoleFrontPods)) {
		name, value := key, args.RoleFrontPods[key]
		if prefix, rest, found := strings.Cut(key, "/"); found {
			if !dnsSubdomain(prefix) {
				return dispatchRoleFront{}, core.InputErrorf("roleFrontPods", "roleFrontPods label %q must have a DNS subdomain before its /", key)
			}
			name = rest
		}
		if !roleFrontLabelRule.MatchString(name) || !roleFrontLabelRule.MatchString(value) {
			return dispatchRoleFront{}, core.InputErrorf("roleFrontPods", "roleFrontPods %q=%q must be a Kubernetes label: letters, digits, '-', '_' and '.', at most 63, starting and ending with a letter or digit", key, value)
		}
	}
	if len(args.RoleFrontPods) > 0 {
		f.pods = args.RoleFrontPods
	}
	if f.enforce && f.pods == nil {
		return dispatchRoleFront{}, core.InputErrorf("roleFrontPods", "roleFront enforce needs roleFrontPods, the labels of the role front's pods: "+
			"the app's NetworkPolicy then admits only those pods to 8766, so no other caller can reach Dispatch and set x-theorem-roles itself")
	}
	return f, nil
}

func (f dispatchRoleFront) refuseOwnPods(s dispatchSettings, mergeWindow bool) error {
	if f.pods == nil || f.namespace != s.namespace {
		return nil
	}
	deployments := append(dispatchAppPodNames(s), s.hostname+"-listener")
	if s.frontDoor {
		deployments = append(deployments, s.hostname+"-tailnet")
	}
	if mergeWindow {
		deployments = append(deployments, dispatchMergeWindowName(s))
	}
	for _, name := range deployments {
		if f.selects(dispatchDeploymentLabels(name)) {
			return core.InputErrorf("roleFrontPods", "roleFrontPods selects this component's Deployment %q in namespace %q. Select only the role front's pods", name, s.namespace)
		}
	}
	if s.migrateStep && f.selects(dispatchMigratePodLabels(s)) {
		return core.InputErrorf("roleFrontPods", "roleFrontPods selects this component's Job %q in namespace %q. Select only the role front's pods", dispatchMigrateJobName(s), s.namespace)
	}
	return nil
}

func (f dispatchRoleFront) selects(labels map[string]string) bool {
	for key, value := range f.pods {
		if label, present := labels[key]; !present || label != value {
			return false
		}
	}
	return true
}

func (f dispatchRoleFront) ingress() networkingv1.NetworkPolicyIngressRuleArray {
	if f.pods == nil {
		return nil
	}
	return networkingv1.NetworkPolicyIngressRuleArray{ingressFrom(8766, networkingv1.NetworkPolicyPeerArray{f.peer()})}
}

func (f dispatchRoleFront) peer() networkingv1.NetworkPolicyPeerArgs {
	return networkingv1.NetworkPolicyPeerArgs{
		NamespaceSelector: &metav1.LabelSelectorArgs{MatchLabels: pulumi.StringMap{"kubernetes.io/metadata.name": pulumi.String(f.namespace)}},
		PodSelector:       &metav1.LabelSelectorArgs{MatchLabels: pulumi.ToStringMap(f.pods)},
	}
}
