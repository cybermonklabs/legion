package sandbox

import (
	"context"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/cybermonklabs/legion/packages/daemon/internal/fault"
)

func releaseKeptAsAnEarlierRelease(t *testing.T, ctx context.Context, r *Runtime, issue string) {
	t.Helper()
	name, err := r.issueSandbox(issue)
	if err != nil {
		t.Fatal(err)
	}
	object, err := r.sandboxClient().Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("read the Sandbox %s: %v", name, err)
	}
	s, err := decodeSandbox(object)
	if err != nil {
		t.Fatal(err)
	}
	if !ownsKeptVolume(s) {
		t.Fatalf("the Sandbox %s owns no kept volume: an earlier release kept only such a Sandbox", name)
	}
	if _, err := r.suspendOver(ctx, s, r.storedPod(name), daemonEnd{}, false); err != nil {
		t.Fatalf("suspend %s as an earlier release did: %v", name, err)
	}
	if _, err := r.awaitPodGone(ctx, s, false); err != nil {
		t.Fatal(err)
	}
	if err := r.kube.CoreV1().Secrets(r.namespace).Delete(ctx, secretName(s.Name), metav1.DeleteOptions{}); err != nil &&
		fault.Kubernetes(fault.KubeSecretDelete, err).Class != fault.Gone {
		t.Fatal(err)
	}
	if err := r.deleteRoleSecrets(ctx, s, r.sandboxRoles(s)); err != nil {
		t.Fatal(err)
	}
	uid := string(s.UID)
	if _, err := r.annotate(ctx, s, map[string]*string{secretsReleasedAnnotation: &uid}); err != nil {
		t.Fatalf("record the deleted Secrets on %s as an earlier release did: %v", name, err)
	}
}
