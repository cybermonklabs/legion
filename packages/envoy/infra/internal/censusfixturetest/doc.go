// Package censusfixturetest serves the census starter's counterparts in one process: the
// Kubernetes API the starter reads and writes, the STS and IAM Credentials endpoints its
// credentials mint through, and the broker's hold route.
//
// The fixture runs no kube-apiserver. Each Kubernetes rule a census test's verdict rests on
// follows the upstream code named here, read at Kubernetes v1.37.0, the release of the module's
// k8s.io/api v0.37.0:
//
//   - A created Job's pod template, and so each of its pods, carries the Job's UID under
//     batch.kubernetes.io/controller-uid and controller-uid and its name under
//     batch.kubernetes.io/job-name and job-name, and the Job selects on
//     batch.kubernetes.io/controller-uid: k8s.io/kubernetes pkg/registry/batch/job/strategy.go,
//     generateSelector, with the keys of k8s.io/api batch/v1 ControllerUidLabel and JobNameLabel
//     and k8s.io/kubernetes pkg/apis/batch/types.go LegacyControllerUidLabel and
//     LegacyJobNameLabel. Before Kubernetes 1.27 generateSelector set and selected on
//     controller-uid alone (v1.26.0, the same file), as SetControllerUIDLabels("controller-uid")
//     makes the fixture do.
//   - The Job controller makes each pod from that template with a controller owner reference that
//     blocks its owner's deletion: k8s.io/kubernetes pkg/controller/job/job_controller.go, which
//     calls CreatePodsWithGenerateName with metav1.NewControllerRef, and
//     pkg/controller/controller_utils.go, GetPodFromTemplate.
//   - A Complete Job carries completionTime, the lastTransitionTime of its Complete condition; a
//     Failed Job carries none: job_controller.go, enactJobFinished; k8s.io/api batch/v1
//     JobStatus.CompletionTime.
//   - A delete whose UID precondition names another UID is refused with 409 Conflict:
//     k8s.io/apiserver pkg/registry/rest/delete.go, BeforeDelete. A batch/v1 delete that names no
//     propagation policy orphans the Job's pods: strategy.go, DefaultGarbageCollectionPolicy.
//   - A foreground delete keeps the Job, with a deletionTimestamp and the foregroundDeletion
//     finalizer, and a later delete of it succeeds and leaves it so: k8s.io/apiserver
//     pkg/registry/generic/registry/store.go, updateForGracefulDeletionAndFinalizers,
//     deletionFinalizersForGarbageCollection and markAsDeleting; k8s.io/apimachinery
//     metav1.DeletePropagationForeground and metav1.FinalizerDeleteDependents. The garbage
//     collector deletes the Job's pods, and removes the finalizer, and so the Job, only once no
//     pod is left: k8s.io/kubernetes pkg/controller/garbagecollector/garbagecollector.go,
//     processDeletingDependentsItem.
//   - A finished Job that carries ttlSecondsAfterFinished is deleted in the foreground, with its
//     UID as the precondition, once that many seconds have passed since the lastTransitionTime of
//     its Complete or Failed condition: k8s.io/kubernetes
//     pkg/controller/ttlafterfinished/ttlafterfinished_controller.go, processJob and
//     jobFinishTime; k8s.io/api batch/v1 JobSpec.TTLSecondsAfterFinished.
//   - Duplicate fixed-name creation returns HTTP 409 AlreadyExists: k8s.io/apiserver
//     pkg/registry/generic/registry/store.go (594-597), pkg/storage/errors/storage.go
//     InterpretCreateError (61-74), and k8s.io/apimachinery pkg/api/errors/errors.go
//     NewAlreadyExists (160-174).
//   - Read failures distinguish 404 NotFound, 403 Forbidden and 500 InternalError:
//     k8s.io/apimachinery pkg/api/errors/errors.go NewNotFound (145), NewForbidden (209),
//     NewInternalError (387), and k8s.io/apiserver pkg/storage/errors/storage.go
//     InterpretGetError (44-57).
//   - CreationTimestamp uses second-precision RFC3339 JSON: k8s.io/apimachinery
//     pkg/apis/meta/v1/time.go Time.MarshalJSON (162-172).
//   - A pod deleted and recreated under the same name has a new immutable UID, while labels
//     remain mutable: k8s.io/apimachinery pkg/apis/meta/v1/types.go (171-181),
//     k8s.io/kubernetes pkg/apis/core/validation/validation.go (5859-5862), and
//     k8s.io/apimachinery pkg/api/validation/objectmeta.go ValidateObjectMetaUpdate (320-367).
//     A current-only label fixture models removal of the legacy label after creation, not the
//     registry's default creation labels.
//
// The controllers run in steps of the fixture's own: each request the fixture serves first takes
// one step, in which the garbage collector deletes the pods of each marked Job that still has
// pods and removes each marked Job that has none, and the TTL-after-finished controller then
// marks each finished Job whose TTL has run out on the fixture's clock. A Job the fixture created
// ends at the first read of it, unless SetJobRunning keeps it running.
//
// The tokens follow their issuers' rules, and SetIDTokenSigner and SetServiceAccountTokenSigner
// sign them with a test's issuer, so the broker's own verification reads them:
//
//   - IAM Credentials' generateIdToken reads its body as google.golang.org/api/iamcredentials/v1
//     GenerateIdTokenRequest (audience, includeEmail and delegates) and mints a token whose aud is
//     the request's audience and which carries the email and email_verified claims only when
//     includeEmail is true, as GenerateIdTokenRequest.IncludeEmail says. It refuses no audience and
//     no request without includeEmail. It refuses with 403 a caller other than the workload
//     principal, a service account other than ReaderServiceAccount and any delegation chain, as IAM
//     refuses a caller that lacks roles/iam.serviceAccountTokenCreator on the account it names: the
//     fixture grants that role to the workload principal on ReaderServiceAccount alone.
//   - A TokenRequest token's sub is system:serviceaccount:<namespace>:<name> of the ServiceAccount
//     the request names, its aud is the request's audiences, its iat and nbf are the mint and its
//     exp is expirationSeconds later: k8s.io/kubernetes pkg/serviceaccount/claims.go, Claims.
//   - The fixture's hold route admits a Google ID token only when it carries ReaderServiceAccount's
//     email with email_verified true, as the broker's reader verification does:
//     github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/google verify.go,
//     callerVerifier.VerifyCaller.
package censusfixturetest
