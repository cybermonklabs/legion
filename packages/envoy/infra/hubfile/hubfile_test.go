package hubfile_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"path"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/cybermonklabs/legion/packages/envoy/infra/hubfile"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
)

const (
	namespace   = "example-hub"
	statefulSet = "example-nats"
	oldPlace    = "example-nats-config"
	annotation  = "example.org/nats-conf"
	oldNatsConf = "include ./auth.conf\nport: 4222\n"
	newNatsConf = "include ./auth.conf\nport: 4223\n"
	flatText    = "authorization {\n  users: []\n}\n"
	oneAccount  = "accounts {\n  EXAMPLE_A {}\n}\n"
	generation  = 7
	hubUID      = "example-uid"
	farAbove    = 20
)

var hubLabels = map[string]string{"example.org/hub": statefulSet}

type cluster struct {
	t       *testing.T
	objects map[string]any
	hubFrom map[string]*appsv1.StatefulSet
	refused string
	calls   []string
}

func (c *cluster) ServeHTTP(out http.ResponseWriter, r *http.Request) {
	c.calls = append(c.calls, r.Method+" "+r.URL.Path)
	out.Header().Set("Content-Type", "application/json")
	object, held := c.objects[r.URL.Path]
	if hub, changes := c.hubFrom[r.URL.Path]; changes {
		delete(c.objects, hubPath)
		if hub != nil {
			c.objects[hubPath] = *hub
		}
	}
	if r.URL.Path == c.refused {
		object = forbidden("the test refuses this read")
		out.WriteHeader(http.StatusForbidden)
	} else if r.Method != http.MethodGet || !held {
		object = metav1.Status{TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"}, Status: "Failure", Code: 404, Reason: metav1.StatusReasonNotFound, Message: r.URL.Path + " is not here"}
		if last := path.Base(r.URL.Path); r.Method != http.MethodGet || !strings.Contains(r.URL.Path, "/namespaces/"+namespace+"/") || last == "configmaps" || last == "pods" || last == "statefulsets" {
			object = forbidden("the test allows get alone")
		}
		out.WriteHeader(int(object.(metav1.Status).Code))
	}
	if err := json.NewEncoder(out).Encode(object); err != nil {
		c.t.Error(err)
	}
}

func forbidden(why string) metav1.Status {
	return metav1.Status{TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"}, Status: "Failure", Code: http.StatusForbidden, Reason: metav1.StatusReasonForbidden, Message: why}
}

func (c *cluster) client() kubernetes.Interface {
	server := httptest.NewServer(c)
	c.t.Cleanup(server.Close)
	client, err := kubernetes.NewForConfig(&rest.Config{Host: server.URL})
	require.NoError(c.t, err)
	return client
}

func (c *cluster) configMap(name string, data map[string]string) {
	c.objects["/api/v1/namespaces/"+namespace+"/configmaps/"+name] = corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace}, Data: data}
}

func (c *cluster) without(name string) {
	delete(c.objects, "/api/v1/namespaces/"+namespace+"/configmaps/"+name)
}

const hubPath = "/apis/apps/v1/namespaces/" + namespace + "/statefulsets/" + statefulSet

func (c *cluster) hub(template corev1.PodTemplateSpec, first, replicas int32) {
	c.hubWithStatus(template, first, replicas, appsv1.StatefulSetStatus{ObservedGeneration: generation, Replicas: replicas})
}

func (c *cluster) hubWithStatus(template corev1.PodTemplateSpec, first, replicas int32, status appsv1.StatefulSetStatus) {
	c.objects[hubPath] = appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{Name: statefulSet, Namespace: namespace, UID: hubUID, Generation: generation},
		Spec: appsv1.StatefulSetSpec{Replicas: &replicas, Ordinals: &appsv1.StatefulSetOrdinals{Start: first},
			Selector: &metav1.LabelSelector{MatchLabels: hubLabels}, Template: template},
		Status: status,
	}
}

func podPath(ordinal int) string {
	return fmt.Sprintf("/api/v1/namespaces/%s/pods/%s-%d", namespace, statefulSet, ordinal)
}

func (c *cluster) pod(ordinal int, template corev1.PodTemplateSpec) {
	name := fmt.Sprintf("%s-%d", statefulSet, ordinal)
	hub := &appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: statefulSet, UID: hubUID}}
	c.objects[podPath(ordinal)] = corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace, Labels: hubLabels, Annotations: template.Annotations,
		OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(hub, appsv1.SchemeGroupVersion.WithKind("StatefulSet"))}}, Spec: template.Spec}
}

func (c *cluster) changePod(ordinal int, change func(*corev1.Pod)) {
	pod := c.objects[podPath(ordinal)].(corev1.Pod)
	change(&pod)
	c.objects[podPath(ordinal)] = pod
}

func relabel(pod *corev1.Pod) { pod.Labels = map[string]string{"example.org/hub": "another"} }

func templateOf(annotations map[string]string, volume string, file corev1.VolumeSource) corev1.PodTemplateSpec {
	return corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Annotations: annotations},
		Spec: corev1.PodSpec{Volumes: []corev1.Volume{
			{Name: "other", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: "example-other"}}}},
			{Name: volume, VolumeSource: file},
		}}}
}

func flatTemplate() corev1.PodTemplateSpec {
	return templateOf(nil, "config", corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: oldPlace}}})
}

func fromConfigMap(name string, items ...corev1.KeyToPath) corev1.VolumeProjection {
	return corev1.VolumeProjection{ConfigMap: &corev1.ConfigMapProjection{LocalObjectReference: corev1.LocalObjectReference{Name: name}, Items: items}}
}

func fromAnnotation(path, field string) corev1.VolumeProjection {
	return corev1.VolumeProjection{DownwardAPI: &corev1.DownwardAPIProjection{Items: []corev1.DownwardAPIVolumeFile{{Path: path, FieldRef: &corev1.ObjectFieldSelector{FieldPath: field}}}}}
}

const annotationField = "metadata.annotations['" + annotation + "']"

func projected(natsConf string, sources ...corev1.VolumeProjection) corev1.PodTemplateSpec {
	return templateOf(map[string]string{annotation: natsConf}, "hub-file", corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{Sources: sources}})
}

func fileOf(t *testing.T, text, natsConf string) hubfile.File {
	t.Helper()
	name, err := hubfile.ConfigMapName(statefulSet, []byte(text))
	require.NoError(t, err)
	named, err := natslayout.WithFileEntry(name, []byte(text))
	require.NoError(t, err)
	return hubfile.File{ConfigMap: name, AuthConf: string(named), NatsConf: natsConf}
}

func (c *cluster) holds(file hubfile.File) corev1.PodTemplateSpec {
	c.configMap(file.ConfigMap, map[string]string{"auth.conf": file.AuthConf})
	return projected(file.NatsConf, fromConfigMap(file.ConfigMap, corev1.KeyToPath{Key: "auth.conf", Path: "auth.conf"}), fromAnnotation("nats.conf", annotationField))
}

func newCluster(t *testing.T) *cluster {
	c := &cluster{t: t, objects: map[string]any{}}
	c.configMap(oldPlace, map[string]string{"auth.conf": flatText, "nats.conf": oldNatsConf})
	return c
}

func (c *cluster) requireFiles(now hubfile.File, ofPods map[string]hubfile.File) {
	c.t.Helper()
	client := c.client()
	file, err := hubfile.Now(c.t.Context(), client, namespace, statefulSet)
	require.NoError(c.t, err)
	require.Equal(c.t, now, file)
	name, err := hubfile.ConfigMapOf(c.objects[hubPath].(appsv1.StatefulSet).Spec.Template.Spec)
	require.NoError(c.t, err)
	require.Equal(c.t, now.ConfigMap, name)
	files, err := hubfile.OfPods(c.t.Context(), client, namespace, statefulSet)
	require.NoError(c.t, err)
	require.Equal(c.t, ofPods, files)
}

// The hub's file of now is the one that the StatefulSet's template names, and each pod's is the one
// that this pod mounts, through a roll from the old place to a file of its own and to the next one.
func TestTheHubsFileFollowsTheRoll(t *testing.T) {
	t.Parallel()
	flat := hubfile.File{ConfigMap: oldPlace, AuthConf: flatText, NatsConf: oldNatsConf}
	first, second := fileOf(t, oneAccount, newNatsConf), fileOf(t, oneAccount+"debug: false\n", newNatsConf+"trace: false\n")
	require.NotEqual(t, first.ConfigMap, second.ConfigMap)

	c := newCluster(t)
	c.hub(flatTemplate(), 0, 3)
	for ordinal := range 3 {
		c.pod(ordinal, flatTemplate())
	}
	c.requireFiles(flat, map[string]hubfile.File{"example-nats-0": flat, "example-nats-1": flat, "example-nats-2": flat})

	next := c.holds(first)
	c.hub(next, 0, 3)
	c.requireFiles(first, map[string]hubfile.File{"example-nats-0": flat, "example-nats-1": flat, "example-nats-2": flat})
	c.pod(2, next)
	c.requireFiles(first, map[string]hubfile.File{"example-nats-0": flat, "example-nats-1": flat, "example-nats-2": first})
	delete(c.objects, "/api/v1/namespaces/"+namespace+"/pods/example-nats-1")
	c.hubWithStatus(next, 0, 3, appsv1.StatefulSetStatus{ObservedGeneration: generation, Replicas: 2})
	c.requireFiles(first, map[string]hubfile.File{"example-nats-0": flat, "example-nats-2": first})

	c.pod(0, next)
	c.pod(1, next)
	c.configMap(oldPlace, map[string]string{"nats.conf": oldNatsConf})
	last := c.holds(second)
	c.hub(last, 0, 3)
	c.pod(2, last)
	c.requireFiles(second, map[string]hubfile.File{"example-nats-0": first, "example-nats-1": first, "example-nats-2": second})
	for _, call := range c.calls {
		require.True(t, strings.HasPrefix(call, "GET "), call)
	}
}

// The pods are those that the StatefulSet declares, from its first ordinal on.
func TestThePodsAreThoseOfTheDeclaredOrdinals(t *testing.T) {
	t.Parallel()
	c := newCluster(t)
	c.hub(flatTemplate(), 5, 2)
	c.pod(5, flatTemplate())
	c.pod(6, flatTemplate())
	flat := hubfile.File{ConfigMap: oldPlace, AuthConf: flatText, NatsConf: oldNatsConf}
	c.requireFiles(flat, map[string]hubfile.File{"example-nats-5": flat, "example-nats-6": flat})
}

// A file in a directory of the volume is not the one that the servers run, whatever its name.
func TestAFileInADirectoryIsNotTheHubsFile(t *testing.T) {
	t.Parallel()
	c := newCluster(t)
	file := fileOf(t, oneAccount, newNatsConf)
	template := c.holds(file)
	template.Spec.Volumes[1].Projected.Sources = append(template.Spec.Volumes[1].Projected.Sources,
		fromConfigMap(oldPlace, corev1.KeyToPath{Key: "auth.conf", Path: "old/auth.conf"}, corev1.KeyToPath{Key: "nats.conf", Path: "old/nats.conf"}))
	c.hub(template, 0, 1)
	c.pod(0, template)
	c.requireFiles(file, map[string]hubfile.File{"example-nats-0": file})
}

// A StatefulSet that gives neither a count nor a first ordinal declares the one server 0.
func TestAStatefulSetWithoutARangeDeclaresOneServer(t *testing.T) {
	t.Parallel()
	c := newCluster(t)
	c.hub(flatTemplate(), 0, 1)
	hub := c.objects[hubPath].(appsv1.StatefulSet)
	hub.Spec.Replicas, hub.Spec.Ordinals = nil, nil
	c.objects[hubPath] = hub
	c.pod(0, flatTemplate())
	flat := hubfile.File{ConfigMap: oldPlace, AuthConf: flatText, NatsConf: oldNatsConf}
	c.requireFiles(flat, map[string]hubfile.File{"example-nats-0": flat})
}

// Only a pod that is not there is left out. One that cannot be read can run another file, also beside
// the declared range.
func TestAPodThatCannotBeReadIsNamed(t *testing.T) {
	t.Parallel()
	for name, ordinal := range map[string]int{"declared": 2, "below the range": 0, "above the range": 3} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newCluster(t)
			c.hub(flatTemplate(), 1, 2)
			c.pod(1, flatTemplate())
			c.refused = podPath(ordinal)
			files, err := hubfile.OfPods(t.Context(), c.client(), namespace, statefulSet)
			require.Empty(t, files)
			require.ErrorContains(t, err, fmt.Sprintf("the pod %s/%s-%d", namespace, statefulSet, ordinal))
			require.ErrorContains(t, err, "the test refuses")
		})
	}
}

// A server that a change took out of the declared range keeps its pod and its file until its clients
// are gone, so the files of the declared servers are not those of the whole hub.
func TestAPodOutsideTheDeclaredRangeIsNotPassedOver(t *testing.T) {
	t.Parallel()
	seen := func(pods int32) appsv1.StatefulSetStatus {
		return appsv1.StatefulSetStatus{ObservedGeneration: generation, Replicas: pods}
	}
	for name, row := range map[string]struct {
		first, replicas int32
		pods            []int
		status          appsv1.StatefulSetStatus
		says            string
	}{
		"the last server ends":                                   {0, 2, []int{0, 1, 2}, seen(3), "does not declare example-nats-2"},
		"the first server ends":                                  {1, 2, []int{0, 1, 2}, seen(3), "does not declare example-nats-0"},
		"the first server ends and a new one is not counted yet": {1, 2, []int{0, 1, 2}, seen(2), "does not declare example-nats-0"},
		"the range moves up by two with the nearer server gone and a new one not counted yet":           {2, 3, []int{0, 2, 3}, seen(2), "does not declare example-nats-0"},
		"two servers fewer with the nearer one gone and a new one not counted yet":                      {0, 3, []int{0, 1, 2, 4}, seen(3), "does not declare example-nats-4"},
		"a server ends on the last ordinal that is read above and a new one is not counted yet":         {0, 3, []int{0, 1, 2, 10}, seen(3), "does not declare example-nats-10"},
		"a server far above the range ends":                                                             {0, 2, []int{0, 1, farAbove}, seen(3), "counts 3 pods"},
		"a server far above the range ends and a new one has no pod yet":                                {0, 3, []int{0, 1, farAbove}, seen(3), "counts 3 pods"},
		"a server far above the range ends and the status is of the StatefulSet before its last change": {0, 2, []int{0, 1, farAbove}, appsv1.StatefulSetStatus{ObservedGeneration: generation - 1, Replicas: 2}, "last change"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newCluster(t)
			c.hubWithStatus(flatTemplate(), row.first, row.replicas, row.status)
			for _, ordinal := range row.pods {
				c.pod(ordinal, flatTemplate())
				if ordinal < int(row.first) || ordinal >= int(row.first+row.replicas) {
					c.changePod(ordinal, func(pod *corev1.Pod) { pod.DeletionTimestamp = &metav1.Time{Time: time.Now()} })
				}
			}
			files, err := hubfile.OfPods(t.Context(), c.client(), namespace, statefulSet)
			require.Empty(t, files)
			require.ErrorContains(t, err, "the StatefulSet "+namespace+"/"+statefulSet)
			require.ErrorContains(t, err, row.says)
		})
	}
}

// A pod with a server's name beside the declared range can run a server that no count of the StatefulSet
// holds, whoever controls it now.
func TestAPodBesideTheRangeCountsWhoeverControlsIt(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*corev1.Pod){
		"other labels":            relabel,
		"no owner":                func(pod *corev1.Pod) { pod.OwnerReferences = nil },
		"a StatefulSet of before": func(pod *corev1.Pod) { pod.OwnerReferences[0].UID = "another" },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newCluster(t)
			c.hub(flatTemplate(), 0, 2)
			for ordinal := range 3 {
				c.pod(ordinal, flatTemplate())
			}
			c.changePod(2, change)
			files, err := hubfile.OfPods(t.Context(), c.client(), namespace, statefulSet)
			require.Empty(t, files)
			require.ErrorContains(t, err, "does not declare example-nats-2")
		})
	}
}

// The status counts the pods that the StatefulSet controls and whose labels fit its selector. A declared
// pod that is none of these would stand in the count for a server outside the range.
func TestAPodThatTheStatefulSetDoesNotCountIsNotTakenForOneOfItsOwn(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*corev1.Pod){
		"other labels":             relabel,
		"no owner":                 func(pod *corev1.Pod) { pod.OwnerReferences = nil },
		"a StatefulSet of before":  func(pod *corev1.Pod) { pod.OwnerReferences[0].UID = "another" },
		"an owner of another kind": func(pod *corev1.Pod) { pod.OwnerReferences[0].Kind = "ReplicaSet" },
		"an owner of another name": func(pod *corev1.Pod) { pod.OwnerReferences[0].Name = "example-other" },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newCluster(t)
			c.hub(flatTemplate(), 0, 2)
			for _, ordinal := range []int{0, 1, farAbove} {
				c.pod(ordinal, flatTemplate())
			}
			c.changePod(1, change)
			files, err := hubfile.OfPods(t.Context(), c.client(), namespace, statefulSet)
			require.Empty(t, files)
			require.ErrorContains(t, err, "the StatefulSet "+namespace+"/"+statefulSet+" does not count the pod example-nats-1")
		})
	}
}

// A StatefulSet's first ordinal can be any number, and a reader that builds each name below it would not end.
func TestARangeThatIsFarTooHighIsRefusedBeforeAPodIsRead(t *testing.T) {
	t.Parallel()
	for first, says := range map[int32]string{990: "the test refuses", 991: "at most 1000 are read", math.MaxInt32: "at most 1000 are read"} {
		t.Run(fmt.Sprint(first), func(t *testing.T) {
			t.Parallel()
			c := newCluster(t)
			c.hub(flatTemplate(), first, 2)
			c.refused = podPath(0)
			files, err := hubfile.OfPods(t.Context(), c.client(), namespace, statefulSet)
			require.Empty(t, files)
			require.ErrorContains(t, err, says)
			require.Equal(t, says == "the test refuses", slices.Contains(c.calls, "GET "+c.refused))
		})
	}
}

// The hub can change while OfPods reads its pods, so a count of them is of the same moment as they are
// only where nothing wrote the StatefulSet between.
func TestAHubThatChangesBetweenTheReadsIsNotPassedOver(t *testing.T) {
	t.Parallel()
	c := newCluster(t)
	c.hub(flatTemplate(), 0, 3)
	for _, ordinal := range []int{0, 1, 2, farAbove} {
		c.pod(ordinal, flatTemplate())
	}
	held := c.objects[hubPath].(appsv1.StatefulSet)
	hub := held.DeepCopy()
	hub.ResourceVersion = "a later one"
	c.hubFrom = map[string]*appsv1.StatefulSet{podPath(2): hub}
	files, err := hubfile.OfPods(t.Context(), c.client(), namespace, statefulSet)
	require.Empty(t, files)
	require.ErrorContains(t, err, "the StatefulSet "+namespace+"/"+statefulSet+" changed while its pods were read")
}

// A second read that fails does not show that the hub stayed as it was.
func TestAHubThatCannotBeReadAgainIsNotPassedOver(t *testing.T) {
	t.Parallel()
	c := newCluster(t)
	c.hub(flatTemplate(), 0, 1)
	c.pod(0, flatTemplate())
	c.hubFrom = map[string]*appsv1.StatefulSet{podPath(0): nil}
	files, err := hubfile.OfPods(t.Context(), c.client(), namespace, statefulSet)
	require.Empty(t, files)
	require.ErrorContains(t, err, "the StatefulSet "+namespace+"/"+statefulSet)
	require.ErrorContains(t, err, hubPath+" is not here")
}

// The legacy-subjects gate gives the same name to the same text, and its test holds the same line. The
// name can stand in the file's own entry, because the hash leaves the entry out.
func TestANameHoldsTheHashOfTheTextWithoutItsEntry(t *testing.T) {
	t.Parallel()
	file := fileOf(t, `server_metadata: {"envoy-login-level": "1"}`+"\n", newNatsConf)
	require.Equal(t, "example-nats-config-c4b0bd5314c975eec30478c1bcade516fafcf57d3a02c44ad460185fc3b1aa96", file.ConfigMap)
	again, err := hubfile.ConfigMapName(statefulSet, []byte(file.AuthConf))
	require.NoError(t, err)
	require.Equal(t, file.ConfigMap, again)
	entry, err := natslayout.FileEntryOf([]byte(file.AuthConf))
	require.NoError(t, err)
	require.Equal(t, file.ConfigMap+" c4b0bd5314c975eec30478c1bcade516fafcf57d3a02c44ad460185fc3b1aa96", entry)
}

// What does not name one whole file is refused by the object that is wrong, for the template and for a
// pod alike.
func TestAFileThatIsNotOneWholeFileIsRefused(t *testing.T) {
	t.Parallel()
	file := fileOf(t, oneAccount, newNatsConf)
	auth, nats := corev1.KeyToPath{Key: "auth.conf", Path: "auth.conf"}, fromAnnotation("nats.conf", annotationField)
	named := namespace + "/" + file.ConfigMap
	for name, row := range map[string]struct {
		template func(c *cluster) corev1.PodTemplateSpec
		says     []string
	}{
		"a missing ConfigMap": {func(c *cluster) corev1.PodTemplateSpec {
			template := c.holds(file)
			c.without(file.ConfigMap)
			return template
		}, []string{named}},
		"a ConfigMap that is optional and missing": {func(c *cluster) corev1.PodTemplateSpec {
			template := flatTemplate()
			template.Spec.Volumes[1].ConfigMap.Optional = new(true)
			c.without(oldPlace)
			return template
		}, []string{namespace + "/" + oldPlace}},
		"the old place without auth-conf": {func(c *cluster) corev1.PodTemplateSpec {
			c.configMap(oldPlace, map[string]string{"nats.conf": oldNatsConf})
			return flatTemplate()
		}, []string{"auth.conf", namespace + "/" + oldPlace}},
		"an empty auth-conf": {func(c *cluster) corev1.PodTemplateSpec {
			c.configMap(oldPlace, map[string]string{"auth.conf": "", "nats.conf": oldNatsConf})
			return flatTemplate()
		}, []string{"auth.conf", namespace + "/" + oldPlace}},
		"an empty nats-conf": {func(c *cluster) corev1.PodTemplateSpec {
			template := c.holds(file)
			template.Annotations[annotation] = ""
			return template
		},
			[]string{"nats.conf", annotation}},
		"no nats-conf": {func(c *cluster) corev1.PodTemplateSpec {
			c.holds(file)
			return projected("", fromConfigMap(file.ConfigMap, auth))
		}, []string{"nats.conf", `"hub-file"`}},
		"nats-conf from no annotation": {func(c *cluster) corev1.PodTemplateSpec {
			c.holds(file)
			return projected(newNatsConf, fromConfigMap(file.ConfigMap, auth), fromAnnotation("nats.conf", "metadata.name"))
		}, []string{"nats.conf", "metadata.name"}},
		"another key than the one that an item names": {func(c *cluster) corev1.PodTemplateSpec {
			c.holds(file)
			return projected(newNatsConf, fromConfigMap(file.ConfigMap, corev1.KeyToPath{Key: "other.conf", Path: "auth.conf"}), nats)
		}, []string{"other.conf", named}},
		"another key than the one that an item of a plain volume names": {func(*cluster) corev1.PodTemplateSpec {
			template := flatTemplate()
			template.Spec.Volumes[1].ConfigMap.Items = []corev1.KeyToPath{{Key: "other.conf", Path: "auth.conf"}, {Key: "nats.conf", Path: "nats.conf"}}
			return template
		}, []string{"other.conf", namespace + "/" + oldPlace}},
		"two files": {func(c *cluster) corev1.PodTemplateSpec {
			c.holds(file)
			return projected(newNatsConf, fromConfigMap(oldPlace), fromConfigMap(file.ConfigMap, auth))
		}, []string{"auth.conf", "two", oldPlace, file.ConfigMap}},
		"two of nats-conf": {func(c *cluster) corev1.PodTemplateSpec {
			c.holds(file)
			return projected(newNatsConf, fromConfigMap(oldPlace), nats)
		},
			[]string{"nats.conf", "two", oldPlace, annotation}},
		"two files and one is binary data": {func(c *cluster) corev1.PodTemplateSpec {
			c.holds(file)
			c.objects["/api/v1/namespaces/"+namespace+"/configmaps/example-binary"] = corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "example-binary", Namespace: namespace}, BinaryData: map[string][]byte{"auth.conf": []byte(oneAccount)}}
			return projected(newNatsConf, fromConfigMap(file.ConfigMap, auth), nats, fromConfigMap("example-binary"))
		}, []string{"auth.conf", "binary", namespace + "/example-binary"}},
		"two of nats-conf and one is binary data": {func(c *cluster) corev1.PodTemplateSpec {
			c.holds(file)
			c.objects["/api/v1/namespaces/"+namespace+"/configmaps/example-binary"] = corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "example-binary", Namespace: namespace}, BinaryData: map[string][]byte{"nats.conf": []byte(newNatsConf)}}
			return projected(newNatsConf, fromConfigMap(file.ConfigMap, auth), nats, fromConfigMap("example-binary"))
		}, []string{"nats.conf", "binary", namespace + "/example-binary"}},
		"two files and one path that the kubelet cleans": {func(c *cluster) corev1.PodTemplateSpec {
			c.holds(file)
			return projected(newNatsConf, fromConfigMap(file.ConfigMap, auth), nats, fromConfigMap(oldPlace, corev1.KeyToPath{Key: "auth.conf", Path: "./auth.conf"}))
		}, []string{"auth.conf", "two", oldPlace, file.ConfigMap}},
		"two of nats-conf and one path that the kubelet cleans": {func(c *cluster) corev1.PodTemplateSpec {
			c.holds(file)
			return projected(newNatsConf, fromConfigMap(oldPlace, corev1.KeyToPath{Key: "nats.conf", Path: "nats.conf"}), fromConfigMap(file.ConfigMap, auth), fromAnnotation(".//nats.conf", annotationField))
		}, []string{"nats.conf", "two", oldPlace, annotation}},
		"auth-conf from an annotation": {func(*cluster) corev1.PodTemplateSpec {
			return projected(oneAccount, fromAnnotation("auth.conf", annotationField), fromConfigMap(oldPlace, corev1.KeyToPath{Key: "nats.conf", Path: "nats.conf"}))
		}, []string{"auth.conf", annotation}},
		"a hash of another text": {func(c *cluster) corev1.PodTemplateSpec {
			template := c.holds(file)
			c.configMap(file.ConfigMap, map[string]string{"auth.conf": strings.Replace(file.AuthConf, "EXAMPLE_A", "EXAMPLE_B", 1)})
			return template
		}, []string{"hash", named}},
		"a text that is no file of a hub": {func(c *cluster) corev1.PodTemplateSpec {
			template := c.holds(file)
			c.configMap(file.ConfigMap, map[string]string{"auth.conf": "include ./EXAMPLE_FILE\n"})
			return template
		}, []string{named, "line 1"}},
		"a name of another StatefulSet": {func(c *cluster) corev1.PodTemplateSpec {
			c.configMap("example-other-config", map[string]string{"auth.conf": flatText, "nats.conf": oldNatsConf})
			return projected(newNatsConf, fromConfigMap("example-other-config"))
		}, []string{namespace + "/example-other-config"}},
		"the hash under the name of another StatefulSet": {func(c *cluster) corev1.PodTemplateSpec {
			name := strings.Replace(file.ConfigMap, statefulSet, "example-other", 1)
			c.configMap(name, map[string]string{"auth.conf": file.AuthConf})
			return projected(newNatsConf, fromConfigMap(name), nats)
		}, []string{"hash", namespace + "/example-other-config-"}},
		"a Secret": {func(c *cluster) corev1.PodTemplateSpec {
			c.holds(file)
			return projected(newNatsConf, fromConfigMap(file.ConfigMap, auth), nats, corev1.VolumeProjection{Secret: &corev1.SecretProjection{LocalObjectReference: corev1.LocalObjectReference{Name: "example"}}})
		}, []string{`"hub-file"`}},
		"a volume of another kind": {func(*cluster) corev1.PodTemplateSpec {
			return templateOf(nil, "config", corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}})
		}, []string{`"config"`}},
		"names with a newline": {func(c *cluster) corev1.PodTemplateSpec {
			c.configMap("example\nname", map[string]string{"nats.conf": oldNatsConf})
			return projected(newNatsConf, fromConfigMap("example\nname", corev1.KeyToPath{Key: "example\nkey", Path: "auth.conf"}))
		}, []string{`example\nname`, `example\nkey`}},
		"no volume": {func(*cluster) corev1.PodTemplateSpec { return corev1.PodTemplateSpec{} }, []string{`"config"`, `"hub-file"`}},
		"the volume of each form": {func(c *cluster) corev1.PodTemplateSpec {
			template := c.holds(file)
			template.Spec.Volumes = append(template.Spec.Volumes, flatTemplate().Spec.Volumes[1])
			return template
		}, []string{"both", `"config"`, `"hub-file"`}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newCluster(t)
			template := row.template(c)
			c.hub(template, 0, 1)
			client := c.client()
			got, err := hubfile.Now(t.Context(), client, namespace, statefulSet)
			require.Empty(t, got)
			for _, says := range append(row.says, "the StatefulSet "+namespace+"/"+statefulSet) {
				require.ErrorContains(t, err, says)
			}
			require.NotContains(t, err.Error(), "EXAMPLE_", "a refusal gives no line of the file")
			require.NotContains(t, err.Error(), "\n", "a refusal is one line")
			c.pod(0, template)
			files, err := hubfile.OfPods(t.Context(), client, namespace, statefulSet)
			require.Empty(t, files)
			for _, says := range append(row.says, "the pod "+namespace+"/example-nats-0") {
				require.ErrorContains(t, err, says)
			}
		})
	}
}

// The name alone is read where one ConfigMap gives auth.conf, and is an error where none or two do.
func TestTheNameOfTheFileIsThatOfOneConfigMap(t *testing.T) {
	t.Parallel()
	auth := corev1.KeyToPath{Key: "auth.conf", Path: "auth.conf"}
	for name, row := range map[string]struct {
		template corev1.PodTemplateSpec
		says     string
	}{
		"no volume":      {corev1.PodTemplateSpec{}, `"hub-file"`},
		"no ConfigMap":   {projected(newNatsConf, fromAnnotation("nats.conf", annotationField)), "from 0 ConfigMaps"},
		"two ConfigMaps": {projected(newNatsConf, fromConfigMap("example-one", auth), fromConfigMap("example-two", auth)), "from 2 ConfigMaps"},
	} {
		got, err := hubfile.ConfigMapOf(row.template.Spec)
		require.Empty(t, got, name)
		require.ErrorContains(t, err, row.says, name)
	}
}

// Without the StatefulSet there is no hub.
func TestAMissingStatefulSetIsNamed(t *testing.T) {
	t.Parallel()
	c := newCluster(t)
	_, ofNow := hubfile.Now(t.Context(), c.client(), namespace, statefulSet)
	_, ofPods := hubfile.OfPods(t.Context(), c.client(), namespace, statefulSet)
	for _, err := range []error{ofNow, ofPods} {
		require.ErrorContains(t, err, "the StatefulSet "+namespace+"/"+statefulSet)
		require.True(t, apierrors.IsNotFound(err), "a caller can tell a hub that is not there from a read that failed: %v", err)
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// An API that does not answer is named without its address, which can hold a credential.
func TestAFailedReadGivesNoAddress(t *testing.T) {
	t.Parallel()
	for kind, object := range map[string]string{
		"statefulsets": "the StatefulSet " + namespace + "/" + statefulSet,
		"pods":         "the pod " + namespace + "/example-nats-0",
		"configmaps":   `the ConfigMap "` + namespace + "/" + oldPlace + `"`,
	} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			c := newCluster(t)
			c.hub(flatTemplate(), 0, 1)
			c.pod(0, flatTemplate())
			server := httptest.NewServer(http.StripPrefix("/access/example-token", c))
			t.Cleanup(server.Close)
			client, err := kubernetes.NewForConfig(&rest.Config{Host: server.URL + "/access/example-token", Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
				if strings.Contains(r.URL.Path, "/"+kind+"/") {
					return nil, errors.New("the test drops this read")
				}
				return http.DefaultTransport.RoundTrip(r)
			})})
			require.NoError(t, err)
			_, err = hubfile.OfPods(t.Context(), client, namespace, statefulSet)
			require.ErrorContains(t, err, object)
			require.ErrorContains(t, err, "the test drops this read")
			require.NotContains(t, err.Error(), "example-token")
		})
	}
}
