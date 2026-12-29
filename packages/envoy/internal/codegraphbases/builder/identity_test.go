package builder

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"cloud.google.com/go/compute/metadata"
	"github.com/sjawhar/envoy/internal/codegraphbases"
)

// Not parallel: the standard metadata client reads GCE_METADATA_HOST.
func TestRunIdentityComesFromPodAndGoogleMetadata(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Metadata-Flavor") != "Google" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("Metadata-Flavor", "Google")
		switch r.URL.Path {
		case "/computeMetadata/v1/instance/attributes/cluster-name":
			io.WriteString(w, "worker-east")
		case "/computeMetadata/v1/instance/service-accounts/default/email":
			io.WriteString(w, "worker@examples.iam.gserviceaccount.com")
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	t.Setenv("GCE_METADATA_HOST", strings.TrimPrefix(srv.URL, "http://"))
	env := map[string]string{
		"POD_NAMESPACE": "test-namespace", "POD_SERVICE_ACCOUNT": "test-worker", "POD_JOB_NAME": "job-from-k8s",
		"POD_UID": fixturePodUID,
	}
	result, err := runIdentity(t.Context(), metadata.NewClient(srv.Client()), func(key string) string { return env[key] })
	if err != nil {
		t.Fatal(err)
	}
	if result.Job != "job-from-k8s" || result.PodUID != fixturePodUID || result.Cluster != "worker-east" ||
		result.KubernetesServiceAccount != "test-namespace/test-worker" || result.GoogleAccount != "worker@examples.iam.gserviceaccount.com" {
		t.Fatalf("result did not identify the writer: %+v", result)
	}
}

func TestRunIdentityRequiresKubernetesAccount(t *testing.T) {
	t.Parallel()
	_, err := runIdentity(t.Context(), nil, func(string) string { return "" })
	if err == nil {
		t.Fatal("result claims a writer when the Job supplied no pod identity")
	}
}

// Not parallel: the standard metadata client reads GCE_METADATA_HOST.
func TestResultBucketsUseTheWorkerRegion(t *testing.T) {
	pair := codegraphbases.BucketPair{"us-west1": publicationWest, "us-central1": publicationCentral}
	for _, tc := range []struct {
		name string
		zone string
		want [2]string
	}{
		{"local before fallback", "projects/42/zones/us-west1-c", [2]string{publicationWest, publicationCentral}},
		{"unknown region", "projects/42/zones/us-east1-b", [2]string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/computeMetadata/v1/instance/zone" || r.Header.Get("Metadata-Flavor") != "Google" {
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Metadata-Flavor", "Google")
				io.WriteString(w, tc.zone)
			}))
			defer srv.Close()
			t.Setenv("GCE_METADATA_HOST", strings.TrimPrefix(srv.URL, "http://"))
			got, err := resultBuckets(t.Context(), metadata.NewClient(srv.Client()), pair)
			wantErr := tc.want == [2]string{}
			if (err != nil) != wantErr || got != tc.want {
				t.Fatalf("result buckets for %s = %v, %v; want %v (error=%t)", tc.zone, got, err, tc.want, wantErr)
			}
		})
	}
}
