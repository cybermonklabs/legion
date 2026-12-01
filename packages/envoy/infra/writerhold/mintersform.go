package writerhold

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// The minter auditor's pinned form: the clauses by which the deployment's cluster-grants/ fence
// (minters-auditor-pinned-form) admits the auditor's run pod, as the preflight judges the pod it
// reads. testdata/mintersauditor-partitions.go.txt is the producer's four partitions, copied from
// its cluster-grants/mintersauditor.go at f8b3b79c06fc5f8c20128659ed414688200202c6 (its pull
// request #7449), lines 272-497: for each of the four types, each field the form pins, to its CEL
// clause, and each field it leaves open, to why. mintersAuditorForm is each pinned clause as Go and
// mintersAuditorInert each open field with its reason, keyed alike, by type and field name;
// TestHoldRunsTheMinterAuditor holds both to the copy, name for name.
const (
	formPodSpec            = "PodSpec"
	formContainer          = "Container"
	formPodSecurityContext = "PodSecurityContext"
	formSecurityContext    = "SecurityContext"
)

// mintersAuditorAccount is the run pod's ServiceAccount, which the pinned form names.
const mintersAuditorAccount = "minters-auditor"

// mintersAuditorFormCommit is the deployment's commit the pinned form is copied from (its
// cluster-grants/mintersauditor.go, testdata/mintersauditor-partitions.go.txt), which a refusal of
// the run pod names.
const mintersAuditorFormCommit = "f8b3b79c06fc"

// podForm is what the pinned form binds to the live CronJob minters-auditor: its pod template's one
// container's image and its environment, in order, each entry a name and a value.
type podForm struct {
	image string
	env   []envPair
}

type envPair struct{ name, value string }

// formJudge judges one pod by the pinned form, collecting each fault, which names its path.
type formJudge struct {
	form   podForm
	faults []string
}

func (j *formJudge) fault(path, format string, args ...any) {
	j.faults = append(j.faults, path+" "+fmt.Sprintf(format, args...))
}

// object judges obj, the object at path, by every clause of fields, in the fields' order. A field
// whose value is JSON null reads as absent, as the API server leaves an unset field out.
func (j *formJudge) object(fields map[string]formClause, path string, obj map[string]any) {
	for _, field := range slices.Sorted(maps.Keys(fields)) {
		value, ok := obj[field]
		fields[field](j, path+"."+field, value, ok && value != nil)
	}
}

// formClause is one pinned field's clause: it judges value, the field's raw JSON at path, absent
// when ok is false, and names each fault through j.
type formClause func(j *formJudge, path string, value any, ok bool)

// jsonText is v as JSON, for a fault's text, with no character escaped for HTML.
func jsonText(v any) string {
	var text strings.Builder
	encoder := json.NewEncoder(&text)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(v); err != nil {
		return fmt.Sprintf("%v", v)
	}
	return strings.TrimSuffix(text.String(), "\n")
}

// jsonSize is the length of a JSON list, object or string, and -1 for any other value.
func jsonSize(v any) int {
	switch v := v.(type) {
	case []any:
		return len(v)
	case map[string]any:
		return len(v)
	case string:
		return len(v)
	}
	return -1
}

// formAbsent is `!has(f)`.
func formAbsent(j *formJudge, path string, value any, ok bool) {
	if ok {
		j.fault(path, "is %s; the pinned form takes it absent", jsonText(value))
	}
}

// formEmpty is `(!has(f) || f.size() == 0)`.
func formEmpty(j *formJudge, path string, value any, ok bool) {
	if ok && jsonSize(value) != 0 {
		j.fault(path, "is %s; the pinned form takes it absent or empty", jsonText(value))
	}
}

// formOff is `(!has(f) || f == false)`.
func formOff(j *formJudge, path string, value any, ok bool) {
	if ok && value != false {
		j.fault(path, "is %s; the pinned form takes it absent or false", jsonText(value))
	}
}

// formFalse is `has(f) && f == false`.
func formFalse(j *formJudge, path string, value any, ok bool) {
	switch {
	case !ok:
		j.fault(path, "is absent; the pinned form takes it false")
	case value != false:
		j.fault(path, "is %s; the pinned form takes it false", jsonText(value))
	}
}

// formAbsentOr is `(!has(f) || f == want)`.
func formAbsentOr(want string) formClause {
	return func(j *formJudge, path string, value any, ok bool) {
		if ok && value != want {
			j.fault(path, "is %s; the pinned form takes it absent or %q", jsonText(value), want)
		}
	}
}

// formIs is `has(f) && f == want`.
func formIs(want string) formClause {
	return func(j *formJudge, path string, value any, ok bool) {
		switch {
		case !ok:
			j.fault(path, "is absent; the pinned form takes it %q", want)
		case value != want:
			j.fault(path, "is %s; the pinned form takes it %q", jsonText(value), want)
		}
	}
}

// formConfined is mintersAuditorConfined: `(!has(f) || (has(f.type) && f.type == "RuntimeDefault"))`.
func formConfined(j *formJudge, path string, value any, ok bool) {
	if !ok {
		return
	}
	if profile, isObject := value.(map[string]any); !isObject || profile["type"] != "RuntimeDefault" {
		j.fault(path, "is %s; the pinned form takes it absent or of type RuntimeDefault", jsonText(value))
	}
}

// formSecurity is mintersAuditorSecurityContext: `(!has(sc) || (every clause of fields over sc))`.
func formSecurity(fields map[string]formClause) formClause {
	return func(j *formJudge, path string, value any, ok bool) {
		if !ok {
			return
		}
		sc, isObject := value.(map[string]any)
		if !isObject {
			j.fault(path, "is %s; the pinned form takes it absent or an object", jsonText(value))
			return
		}
		j.object(fields, path, sc)
	}
}

// formBoundNodeName is the nodeName clause in its bound form, a Pod object's, where an UPDATE
// carries the scheduler's binding: the pod this preflight reads is bound, so nodeName passes absent
// or as the scheduler set it, a name.
func formBoundNodeName(j *formJudge, path string, value any, ok bool) {
	if _, isName := value.(string); ok && !isName {
		j.fault(path, "is %s; the pinned form takes it absent or a node's name", jsonText(value))
	}
}

// formContainers is `has(s.containers) && s.containers.size() == 1 && s.containers.all(c, every
// clause of the container's fields)`.
func formContainers(j *formJudge, path string, value any, ok bool) {
	containers, isList := value.([]any)
	if !ok || !isList || len(containers) != 1 {
		j.fault(path, "is %s; the pinned form takes exactly one container", jsonText(value))
		return
	}
	for i, c := range containers {
		at := fmt.Sprintf("%s[%d]", path, i)
		container, isObject := c.(map[string]any)
		if !isObject {
			j.fault(at, "is %s; the pinned form takes an object", jsonText(c))
			continue
		}
		j.object(pinnedContainerFields, at, container)
	}
}

// formImage is `c.image == <the CronJob's image>`.
func formImage(j *formJudge, path string, value any, ok bool) {
	if !ok || value != j.form.image {
		j.fault(path, "is %s; the pinned form takes the CronJob's image %q", jsonText(value), j.form.image)
	}
}

// formEnv is `has(c.env) && c.env.size() == <the CronJob's count> && c.env[i].name == <its name> &&
// has(c.env[i].value) && c.env[i].value == <its value> && !has(c.env[i].valueFrom)` for each entry
// of the CronJob's environment, in its order.
func formEnv(j *formJudge, path string, value any, ok bool) {
	env, isList := value.([]any)
	if !ok || !isList || len(env) != len(j.form.env) {
		j.fault(path, "is %s; the pinned form takes the CronJob's %d entries, in its order", jsonText(value), len(j.form.env))
		return
	}
	for i, want := range j.form.env {
		entry, _ := env[i].(map[string]any)
		got, hasValue := entry["value"]
		_, from := entry["valueFrom"]
		if entry["name"] != want.name || !hasValue || got != want.value || from {
			j.fault(fmt.Sprintf("%s[%d]", path, i), "is %s; the pinned form takes the CronJob's %s=%q there, by value", jsonText(env[i]), want.name, want.value)
		}
	}
}

// formResources is the container's resources clause: absent, or no claim, and no request or limit
// but cpu, memory and ephemeral-storage.
func formResources(j *formJudge, path string, value any, ok bool) {
	if !ok {
		return
	}
	resources, isObject := value.(map[string]any)
	if !isObject {
		j.fault(path, "is %s; the pinned form takes it absent or an object", jsonText(value))
		return
	}
	claims, has := resources["claims"]
	formEmpty(j, path+".claims", claims, has && claims != nil)
	for _, kind := range []string{"limits", "requests"} {
		amounts, has := resources[kind]
		if !has || amounts == nil {
			continue
		}
		named, isObject := amounts.(map[string]any)
		if !isObject {
			j.fault(path+"."+kind, "is %s; the pinned form takes it absent or an object", jsonText(amounts))
			continue
		}
		for _, name := range slices.Sorted(maps.Keys(named)) {
			if !slices.Contains([]string{"cpu", "memory", "ephemeral-storage"}, name) {
				j.fault(path+"."+kind+"."+name, "is set; the pinned form takes no amount but cpu, memory and ephemeral-storage")
			}
		}
	}
}

// formCapabilities is `(!has(f) || !has(f.add) || f.add.size() == 0)`.
func formCapabilities(j *formJudge, path string, value any, ok bool) {
	if !ok {
		return
	}
	capabilities, isObject := value.(map[string]any)
	if !isObject {
		j.fault(path, "is %s; the pinned form takes it absent or an object", jsonText(value))
		return
	}
	add, has := capabilities["add"]
	formEmpty(j, path+".add", add, has && add != nil)
}

// pinnedPodSecurityFields is mintersAuditorPinnedPodSecurityFields.
var pinnedPodSecurityFields = map[string]formClause{
	"appArmorProfile": formConfined,
	"seccompProfile":  formConfined,
	"seLinuxOptions":  formAbsent,
	"sysctls":         formEmpty,
	"windowsOptions":  formAbsent,
}

// pinnedContainerSecurityFields is mintersAuditorPinnedContainerSecurityFields.
var pinnedContainerSecurityFields = map[string]formClause{
	"allowPrivilegeEscalation": formOff,
	"appArmorProfile":          formConfined,
	"capabilities":             formCapabilities,
	"privileged":               formOff,
	"procMount":                formAbsentOr("Default"),
	"seLinuxOptions":           formAbsent,
	"seccompProfile":           formConfined,
	"windowsOptions":           formAbsent,
}

// pinnedContainerFields is mintersAuditorPinnedContainerFields, its image and environment bound to
// the live CronJob's (podForm).
var pinnedContainerFields = map[string]formClause{
	"args":                   formEmpty,
	"command":                formEmpty,
	"env":                    formEnv,
	"envFrom":                formEmpty,
	"image":                  formImage,
	"lifecycle":              formAbsent,
	"livenessProbe":          formAbsent,
	"ports":                  formEmpty,
	"readinessProbe":         formAbsent,
	"restartPolicy":          formAbsent,
	"restartPolicyRules":     formAbsent,
	"resources":              formResources,
	"securityContext":        formSecurity(pinnedContainerSecurityFields),
	"startupProbe":           formAbsent,
	"stdin":                  formOff,
	"stdinOnce":              formOff,
	"terminationMessagePath": formAbsentOr("/dev/termination-log"),
	"tty":                    formOff,
	"volumeDevices":          formEmpty,
	"volumeMounts":           formEmpty,
	"workingDir":             formAbsentOr(""),
}

// pinnedPodFields is mintersAuditorPinnedPodFields in its bound form, a Pod object's.
var pinnedPodFields = map[string]formClause{
	"automountServiceAccountToken": formFalse,
	"containers":                   formContainers,
	"dnsConfig":                    formAbsent,
	"dnsPolicy":                    formAbsentOr("ClusterFirst"),
	"enableServiceLinks":           formFalse,
	"ephemeralContainers":          formEmpty,
	"evictionResponders":           formAbsent,
	"hostAliases":                  formEmpty,
	"hostIPC":                      formOff,
	"hostNetwork":                  formOff,
	"hostPID":                      formOff,
	"initContainers":               formEmpty,
	"nodeName":                     formBoundNodeName,
	"resourceClaims":               formEmpty,
	"schedulingGroup":              formAbsent,
	"securityContext":              formSecurity(pinnedPodSecurityFields),
	"serviceAccount":               formAbsentOr(mintersAuditorAccount),
	"serviceAccountName":           formIs(mintersAuditorAccount),
	"shareProcessNamespace":        formOff,
	"volumes":                      formEmpty,
	"workloadRef":                  formAbsent,
}

// mintersAuditorForm is every pinned clause of the copy, by type and field name.
var mintersAuditorForm = map[string]map[string]formClause{
	formPodSpec:            pinnedPodFields,
	formContainer:          pinnedContainerFields,
	formPodSecurityContext: pinnedPodSecurityFields,
	formSecurityContext:    pinnedContainerSecurityFields,
}

// mintersAuditorInert is every field the copy leaves open, by type and field name, to the copy's
// reason: mintersAuditorInertPodFields, mintersAuditorInertContainerFields,
// mintersAuditorInertPodSecurityFields and mintersAuditorInertContainerSecurityFields. An open field
// stays outside the judgement.
var mintersAuditorInert = map[string]map[string]string{
	formPodSpec: {
		"activeDeadlineSeconds":         "a time bound on the run",
		"affinity":                      "placement only; Autopilot may set it",
		"hostUsers":                     "false only moves the pod into a user namespace, with fewer privileges",
		"hostname":                      "the pod's own host name",
		"hostnameOverride":              "the pod's own host name",
		"imagePullSecrets":              "credentials to pull the image, whose bytes the digest fixes",
		"nodeSelector":                  "placement only; Autopilot may set it",
		"os":                            "the node operating system the pod asks for",
		"overhead":                      "resource accounting, which the RuntimeClass admission sets",
		"preemptionPolicy":              "scheduling priority; the Priority admission sets it",
		"priority":                      "scheduling priority; the Priority admission sets it",
		"priorityClassName":             "scheduling priority",
		"readinessGates":                "conditions the pod's readiness waits on",
		"resources":                     "pod-level amounts of cpu, memory and hugepages alone; the API refuses another resource name and every claim there (k8s.io/api v0.36.2 core/v1/types.go:4451-4453)",
		"restartPolicy":                 "a Job takes Never or OnFailure; a restart reruns the pinned container",
		"runtimeClassName":              "which of the cluster's runtimes runs the pinned container",
		"schedulerName":                 "placement only; the API server defaults it",
		"schedulingGates":               "placement only: holds the pod back from scheduling",
		"setHostnameAsFQDN":             "the pod's own host name",
		"subdomain":                     "the pod's own DNS name",
		"terminationGracePeriodSeconds": "a time bound on shutdown; the API server defaults it",
		"tolerations":                   "placement only; the DefaultTolerationSeconds admission and Autopilot add some",
		"topologySpreadConstraints":     "placement only",
	},
	formContainer: {
		"imagePullPolicy":          "when the kubelet pulls the image, whose bytes the digest fixes",
		"name":                     "the container's label",
		"resizePolicy":             "whether a resource resize restarts the container",
		"terminationMessagePolicy": "how the kubelet reads a termination message; FallbackToLogsOnError copies the tail of the log, which the same readers already have, into the pod's status",
	},
	formPodSecurityContext: {
		"fsGroup":                  "the group that owns a mounted volume; the pinned form admits no volume",
		"fsGroupChangePolicy":      "when the kubelet relabels a mounted volume's ownership; the pinned form admits no volume",
		"runAsGroup":               "the group id each container runs as; the container's filesystem is the image's",
		"runAsNonRoot":             "refuses the pod when the image's user is root; it can only stop the run",
		"runAsUser":                "the user id each container runs as; the container's filesystem is the image's",
		"seLinuxChangePolicy":      "how the kubelet relabels a mounted volume for SELinux; the pinned form admits no volume",
		"supplementalGroups":       "more group ids for each container; the container's filesystem is the image's",
		"supplementalGroupsPolicy": "whether the kubelet keeps the image's own groups beside supplementalGroups",
	},
	formSecurityContext: {
		"readOnlyRootFilesystem": "a read-only root filesystem stops the run before the check: entrypoint.sh makes its work directory with mktemp -d and writes each cluster's kubeconfig and each render object there",
		"runAsGroup":             "the group id the container runs as; the container's filesystem is the image's",
		"runAsNonRoot":           "refuses the pod when the image's user is root; it can only stop the run",
		"runAsUser":              "the user id the container runs as; the container's filesystem is the image's",
	},
}

// unclassifiedFields names each key the copy neither pins nor names inert, read from the pod's raw
// spec, not a decoded struct, so a field the linked client does not know is still seen: in the pod
// spec, in each container, and in the pod's and each container's securityContext, each by its path.
func unclassifiedFields(spec map[string]any) []string {
	var faults []string
	check := func(typ, path string, obj map[string]any) {
		for _, key := range slices.Sorted(maps.Keys(obj)) {
			_, pinned := mintersAuditorForm[typ][key]
			_, inert := mintersAuditorInert[typ][key]
			if !pinned && !inert {
				faults = append(faults, path+"."+key+" is a field the pinned form neither pins nor names inert")
			}
		}
	}
	check(formPodSpec, "spec", spec)
	if sc, ok := spec["securityContext"].(map[string]any); ok {
		check(formPodSecurityContext, "spec.securityContext", sc)
	}
	containers, _ := spec["containers"].([]any)
	for i, c := range containers {
		container, ok := c.(map[string]any)
		if !ok {
			continue
		}
		at := fmt.Sprintf("spec.containers[%d]", i)
		check(formContainer, at, container)
		if sc, ok := container["securityContext"].(map[string]any); ok {
			check(formSecurityContext, at+".securityContext", sc)
		}
	}
	return faults
}

// judgePod is each way spec, a run pod's raw spec, breaks the pinned form bound to form: each key
// the copy does not classify (unclassifiedFields), then each pinned field whose clause it breaks,
// each naming its path. None means the pod is in the pinned form.
func judgePod(form podForm, spec map[string]any) []string {
	j := &formJudge{form: form, faults: unclassifiedFields(spec)}
	j.object(pinnedPodFields, "spec", spec)
	return j.faults
}
