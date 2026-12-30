package hubfile_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/sjawhar/envoy/infra/hubfile"
	"github.com/sjawhar/envoy/natslayout"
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
)

type cluster struct {
	t       *testing.T
	objects map[string]any
	calls   []string
}

func (c *cluster) ServeHTTP(out http.ResponseWriter, r *http.Request) {
	c.calls = append(c.calls, r.Method+" "+r.URL.Path)
	out.Header().Set("Content-Type", "application/json")
	object, held := c.objects[r.URL.Path]
	if r.Method != http.MethodGet || !held {
		object = metav1.Status{TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"}, Status: "Failure", Code: 404, Reason: metav1.StatusReasonNotFound, Message: r.URL.Path + " is not here"}
		if r.Method != http.MethodGet || !strings.Contains(r.URL.Path, "/namespaces/"+namespace+"/") || strings.HasSuffix(r.URL.Path, "s") {
			object = metav1.Status{TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"}, Status: "Failure", Code: 403, Reason: metav1.StatusReasonForbidden, Message: "the test allows get alone"}
		}
		out.WriteHeader(int(object.(metav1.Status).Code))
	}
	if err := json.NewEncoder(out).Encode(object); err != nil {
		c.t.Error(err)
	}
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

func (c *cluster) hub(template corev1.PodTemplateSpec, first, replicas int32) {
	c.objects["/apis/apps/v1/namespaces/"+namespace+"/statefulsets/"+statefulSet] = appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{Name: statefulSet, Namespace: namespace},
		Spec:       appsv1.StatefulSetSpec{Replicas: &replicas, Ordinals: &appsv1.StatefulSetOrdinals{Start: first}, Template: template},
	}
}

func (c *cluster) pod(ordinal int, template corev1.PodTemplateSpec) {
	name := fmt.Sprintf("%s-%d", statefulSet, ordinal)
	c.objects["/api/v1/namespaces/"+namespace+"/pods/"+name] = corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace, Annotations: template.Annotations}, Spec: template.Spec}
}

func templateOf(annotations map[string]string, config corev1.VolumeSource) corev1.PodTemplateSpec {
	return corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Annotations: annotations},
		Spec: corev1.PodSpec{Volumes: []corev1.Volume{{Name: "pid", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}}, {Name: "config", VolumeSource: config}}}}
}

func flatTemplate() corev1.PodTemplateSpec {
	return templateOf(nil, corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: oldPlace}}})
}

func fromConfigMap(name string, items ...corev1.KeyToPath) corev1.VolumeProjection {
	return corev1.VolumeProjection{ConfigMap: &corev1.ConfigMapProjection{LocalObjectReference: corev1.LocalObjectReference{Name: name}, Items: items}}
}

func fromAnnotation(path, field string) corev1.VolumeProjection {
	return corev1.VolumeProjection{DownwardAPI: &corev1.DownwardAPIProjection{Items: []corev1.DownwardAPIVolumeFile{{Path: path, FieldRef: &corev1.ObjectFieldSelector{FieldPath: field}}}}}
}

const annotationField = "metadata.annotations['" + annotation + "']"

func projected(natsConf string, sources ...corev1.VolumeProjection) corev1.PodTemplateSpec {
	return templateOf(map[string]string{annotation: natsConf}, corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{Sources: sources}})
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
	files, err := hubfile.OfPods(c.t.Context(), client, namespace, statefulSet)
	require.NoError(c.t, err)
	require.Equal(c.t, ofPods, files)
}

// The hub's file of now is the one that the StatefulSet's template names, and each pod's is the one
// that this pod mounts, through a roll from the old place to a file of its own and to the next one.
func TestTheHubsFileFollowsTheRoll(t *testing.T) {
	t.Parallel()
	flat := hubfile.File{ConfigMap: oldPlace, AuthConf: flatText, NatsConf: oldNatsConf}
	first, second := fileOf(t, oneAccount, newNatsConf), fileOf(t, oneAccount+"port: 4224\n", newNatsConf)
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
	c.requireFiles(first, map[string]hubfile.File{"example-nats-0": flat, "example-nats-2": first})

	c.pod(0, next)
	c.pod(1, next)
	c.configMap(oldPlace, map[string]string{"nats.conf": oldNatsConf})
	c.hub(c.holds(second), 0, 3)
	c.requireFiles(second, map[string]hubfile.File{"example-nats-0": first, "example-nats-1": first, "example-nats-2": first})
	for _, call := range c.calls {
		require.True(t, strings.HasPrefix(call, "GET "), call)
	}
}

// The pods are those that the StatefulSet declares, from its first ordinal on.
func TestThePodsAreThoseOfTheDeclaredOrdinals(t *testing.T) {
	t.Parallel()
	c := newCluster(t)
	c.hub(flatTemplate(), 5, 2)
	for ordinal := range 8 {
		c.pod(ordinal, flatTemplate())
	}
	flat := hubfile.File{ConfigMap: oldPlace, AuthConf: flatText, NatsConf: oldNatsConf}
	c.requireFiles(flat, map[string]hubfile.File{"example-nats-5": flat, "example-nats-6": flat})
}

// A file under a name with a hash has the hash of its text without its own entry, so the name can stand
// in the entry.
func TestANameHoldsTheHashOfTheTextWithoutItsEntry(t *testing.T) {
	t.Parallel()
	file := fileOf(t, oneAccount, newNatsConf)
	again, err := hubfile.ConfigMapName(statefulSet, []byte(file.AuthConf))
	require.NoError(t, err)
	require.Equal(t, file.ConfigMap, again)
	entry, err := natslayout.FileEntryOf([]byte(file.AuthConf))
	require.NoError(t, err)
	require.Equal(t, file.ConfigMap+" "+strings.TrimPrefix(file.ConfigMap, oldPlace+"-"), entry)
	_, err = hubfile.ConfigMapName(statefulSet, []byte("include ./other.conf\n"))
	require.Error(t, err)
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
		"the old place without auth.conf": {func(c *cluster) corev1.PodTemplateSpec {
			c.configMap(oldPlace, map[string]string{"nats.conf": oldNatsConf})
			return flatTemplate()
		}, []string{"auth.conf", namespace + "/" + oldPlace}},
		"an empty auth.conf": {func(c *cluster) corev1.PodTemplateSpec {
			c.configMap(oldPlace, map[string]string{"auth.conf": "", "nats.conf": oldNatsConf})
			return flatTemplate()
		}, []string{"auth.conf", namespace + "/" + oldPlace}},
		"an empty nats.conf": {func(c *cluster) corev1.PodTemplateSpec {
			template := c.holds(file)
			template.Annotations[annotation] = ""
			return template
		},
			[]string{"nats.conf", annotation}},
		"no nats.conf": {func(c *cluster) corev1.PodTemplateSpec {
			c.holds(file)
			return projected("", fromConfigMap(file.ConfigMap, auth))
		}, []string{"nats.conf", "config"}},
		"nats.conf from no annotation": {func(c *cluster) corev1.PodTemplateSpec {
			c.holds(file)
			return projected(newNatsConf, fromConfigMap(file.ConfigMap, auth), fromAnnotation("nats.conf", "metadata.name"))
		}, []string{"nats.conf", "metadata.name"}},
		"another key than the one that an item names": {func(c *cluster) corev1.PodTemplateSpec {
			c.holds(file)
			return projected(newNatsConf, fromConfigMap(file.ConfigMap, corev1.KeyToPath{Key: "other.conf", Path: "auth.conf"}), nats)
		}, []string{"other.conf", named}},
		"two files": {func(c *cluster) corev1.PodTemplateSpec {
			c.holds(file)
			return projected(newNatsConf, fromConfigMap(oldPlace), fromConfigMap(file.ConfigMap, auth))
		}, []string{"auth.conf", "two", oldPlace, file.ConfigMap}},
		"two of nats.conf": {func(c *cluster) corev1.PodTemplateSpec {
			c.holds(file)
			return projected(newNatsConf, fromConfigMap(oldPlace), nats)
		},
			[]string{"nats.conf", "two", oldPlace, annotation}},
		"a hash of another text": {func(c *cluster) corev1.PodTemplateSpec {
			template := c.holds(file)
			c.configMap(file.ConfigMap, map[string]string{"auth.conf": strings.Replace(file.AuthConf, "EXAMPLE_A", "EXAMPLE_B", 1)})
			return template
		}, []string{"hash", named}},
		"a name of another StatefulSet": {func(c *cluster) corev1.PodTemplateSpec {
			c.configMap("example-other-config", map[string]string{"auth.conf": flatText, "nats.conf": oldNatsConf})
			return projected(newNatsConf, fromConfigMap("example-other-config"))
		}, []string{namespace + "/example-other-config"}},
		"a Secret": {func(c *cluster) corev1.PodTemplateSpec {
			c.holds(file)
			return projected(newNatsConf, fromConfigMap(file.ConfigMap, auth), nats, corev1.VolumeProjection{Secret: &corev1.SecretProjection{LocalObjectReference: corev1.LocalObjectReference{Name: "example"}}})
		}, []string{"config"}},
		"a volume of another kind": {func(*cluster) corev1.PodTemplateSpec {
			return templateOf(nil, corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}})
		}, []string{"config"}},
		"no volume": {func(*cluster) corev1.PodTemplateSpec { return corev1.PodTemplateSpec{} }, []string{"config"}},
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
			c.pod(0, template)
			files, err := hubfile.OfPods(t.Context(), client, namespace, statefulSet)
			require.Empty(t, files)
			for _, says := range append(row.says, "the pod "+namespace+"/example-nats-0") {
				require.ErrorContains(t, err, says)
			}
		})
	}
}

// Without the StatefulSet there is no hub.
func TestAMissingStatefulSetIsNamed(t *testing.T) {
	t.Parallel()
	c := newCluster(t)
	_, err := hubfile.Now(t.Context(), c.client(), namespace, statefulSet)
	require.ErrorContains(t, err, "the StatefulSet "+namespace+"/"+statefulSet)
	_, err = hubfile.OfPods(t.Context(), c.client(), namespace, statefulSet)
	require.ErrorContains(t, err, "the StatefulSet "+namespace+"/"+statefulSet)
}

// An API that does not answer is named without its address, which can hold a credential.
func TestAFailedReadGivesNoAddress(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(nil)
	client, err := kubernetes.NewForConfig(&rest.Config{Host: server.URL + "/access/example-token"})
	require.NoError(t, err)
	server.Close()
	hub := appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: statefulSet, Namespace: namespace}, Spec: appsv1.StatefulSetSpec{Template: flatTemplate()}}
	_, ofConfigMap := hubfile.Of(t.Context(), client, &hub)
	require.ErrorContains(t, ofConfigMap, "the ConfigMap "+namespace+"/"+oldPlace)
	_, ofStatefulSet := hubfile.Now(t.Context(), client, namespace, statefulSet)
	for _, err := range []error{ofConfigMap, ofStatefulSet} {
		require.ErrorContains(t, err, "connect")
		require.NotContains(t, err.Error(), "example-token")
	}
}
