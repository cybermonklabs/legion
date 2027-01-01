package gcp

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"

	"cloud.google.com/go/iam/apiv1/iampb"
	"cloud.google.com/go/secretmanager/apiv1/secretmanagerpb"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/shellword"
)

const createLabel = secretstore.CreateLabel

func newCreateToken() string {
	var token [16]byte
	_, _ = rand.Read(token[:])
	return hex.EncodeToString(token[:])
}

func (b *writer) PrepareCreate(id string, tags map[string]string) secretstore.Create {
	return &newSecret{b: b, name: id, secretID: strings.TrimPrefix(id, b.parent()+"/secrets/"), display: b.displayName(id), tags: tags, token: newCreateToken()}
}

const addPermission = "secretmanager.versions.add"

func (n *newSecret) Begin(ctx context.Context) (secretstore.DiscardOutcome, error) {
	b := n.b
	callCtx, cancel := n.b.deadline.Bound(ctx)
	_, err := b.client.CreateSecret(callCtx, &secretmanagerpb.CreateSecretRequest{
		Parent:   b.parent(),
		SecretId: n.secretID,
		Secret: &secretmanagerpb.Secret{
			Replication: &secretmanagerpb.Replication{
				Replication: &secretmanagerpb.Replication_Automatic_{
					Automatic: &secretmanagerpb.Replication_Automatic{
						CustomerManagedEncryption: &secretmanagerpb.CustomerManagedEncryption{
							KmsKeyName: b.settings.KMSKeyName,
						},
					},
				},
			},
			Annotations: n.tags,
			Labels:      map[string]string{createLabel: n.token},
		},
	})
	cancel()
	if err != nil {
		if gcpDefiniteRefusal(err) {
			return secretstore.MadeNothing, err
		}
		outcome, left := n.settleLostCreate(ctx)
		return outcome, fmt.Errorf("%w; %s", err, left)
	}
	if b.mayNotAdd(ctx, n.name) {
		refusal := fmt.Errorf("%s may create %s but not add its value: IAM grants it no %s on the secret, so no value was asked for; %s", b.Identity(), n.name, addPermission, b.ChooseAnother())
		outcome, left := n.Discard(ctx)
		if left != nil {
			return outcome, fmt.Errorf("%w; %w", refusal, left)
		}
		return outcome, refusal
	}
	return secretstore.MadeNothing, nil
}

func (b *writer) mayNotAdd(ctx context.Context, id string) bool {
	ctx, cancel := b.deadline.Bound(ctx)
	defer cancel()
	held, err := b.client.TestIamPermissions(ctx, &iampb.TestIamPermissionsRequest{Resource: id, Permissions: []string{addPermission}})
	return err == nil && !slices.Contains(held.GetPermissions(), addPermission)
}

func (n *newSecret) settleLostCreate(ctx context.Context) (secretstore.DiscardOutcome, string) {
	lost := "the store's answer leaves open whether it made " + n.name
	getCtx, cancel := n.b.deadline.Bound(ctx)
	secret, err := n.b.client.GetSecret(getCtx, &secretmanagerpb.GetSecretRequest{Name: n.name})
	cancel()
	switch {
	case status.Code(err) == codes.NotFound:
		return secretstore.KeptUnknown, fmt.Sprintf("%s, and reading it back did not find it then, but a create the store has not finished may still land: `%s` shows whether it is there, and one whose %s label is %s, with `versions: none`, is this create's empty secret, which %s clears",
			lost, n.agentSecrets("secret", "show", n.display), createLabel, n.token, n.clearCommand())
	case err != nil:
		return secretstore.KeptUnknown, fmt.Sprintf("%s, and reading it back failed, so whether this create made it is unknown: %s shows its labels, and one whose %s label is %s is this create's, and with no version it is an empty secret, which %s clears. Reading it failed: %v",
			lost, n.b.gcloud("secrets", "describe", n.secretID, "--project", n.b.settings.GCPProject), createLabel, n.token, n.clearCommand(), err)
	case secret.GetLabels()[createLabel] != n.token:
		return secretstore.KeptOthers, lost + "; reading it back finds a secret this create did not make (its " + createLabel + " label is not this create's), so it is left as it is"
	}
	outcome, left := n.discardRead(ctx, secret, lost+"; reading it back finds it made by this create")
	if left != nil {
		return outcome, left.Error()
	}
	return outcome, lost + "; reading it back finds it, made by this create and empty, so it is deleted again and nothing stays"
}

func (b *writer) countVersions(ctx context.Context, id string) (int, error) {
	ctx, cancel := b.deadline.Bound(ctx)
	defer cancel()
	versions, err := b.versionStates(ctx, id)
	return len(versions), err
}

func (b *writer) deleteOutright(ctx context.Context, id, etag string) error {
	ctx, cancel := b.deadline.Bound(ctx)
	defer cancel()
	return b.client.DeleteSecret(ctx, &secretmanagerpb.DeleteSecretRequest{Name: id, Etag: etag})
}

func (b *writer) gcloud(args ...string) string {
	quoted := make([]string, len(args))
	for i, arg := range args {
		quoted[i] = shellword.Word(arg)
	}
	return fmt.Sprintf("`%sgcloud %s` (as %s)", b.gcloudPin(), strings.Join(quoted, " "), b.Identity())
}

func (b *writer) gcloudPin() string {
	switch b.source {
	case sourceChosenGcloud:
		return b.RerunPrefix()
	case sourceActiveGcloud:
		return "CLOUDSDK_CORE_ACCOUNT=" + shellword.Word(b.gcloudAccount) + " "
	case sourceCredentialsFile:
		return "CLOUDSDK_AUTH_CREDENTIAL_FILE_OVERRIDE=" + shellword.Word(b.credentialsFile) + " "
	}
	return ""
}

func (b *writer) agentSecrets(words ...string) string {
	return shellword.Command(b.RerunPrefix(), words...)
}

type newSecret struct {
	b                       *writer
	name, secretID, display string
	token                   string
	tags                    map[string]string
	mayHoldValue, deleted   atomic.Bool
}

func (n *newSecret) Store(ctx context.Context, value string) error {
	n.mayHoldValue.Store(true)
	ctx, cancel := n.b.deadline.Bound(ctx)
	defer cancel()
	_, err := n.b.addVersion(ctx, n.name, value)
	if err != nil && gcpDefiniteRefusal(err) {
		n.mayHoldValue.Store(false)
	}
	return err
}

func (n *newSecret) Discard(ctx context.Context) (secretstore.DiscardOutcome, error) {
	getCtx, cancel := n.b.deadline.Bound(ctx)
	secret, err := n.b.client.GetSecret(getCtx, &secretmanagerpb.GetSecretRequest{Name: n.name})
	cancel()
	switch {
	case status.Code(err) == codes.NotFound:
		n.deleted.Store(true)
		return secretstore.DeletedEmpty, nil
	case err != nil:
		return secretstore.KeptUnknown, fmt.Errorf("reading %s before cleanup failed, so it is left as it is: %s. Reading it failed: %w", n.name, n.Unsettled(), err)
	}
	return n.discardRead(ctx, secret, "")
}

func (n *newSecret) discardRead(ctx context.Context, secret *secretmanagerpb.Secret, why string) (secretstore.DiscardOutcome, error) {
	if why != "" {
		why += "; "
	}
	if secret.GetLabels()[createLabel] != n.token {
		return secretstore.KeptOthers, fmt.Errorf("%sanother writer now holds %s (its %s label is not this create's), so it is left as it is: `%s` shows it", why, n.name, createLabel, n.agentSecrets("secret", "show", n.display))
	}
	addLost := n.mayHoldValue.Load()
	versions, err := n.b.countVersions(ctx, n.name)
	switch {
	case err != nil:
		return secretstore.KeptUnknown, fmt.Errorf("%slisting the secret's versions failed, so it stays: whether %s holds the value is unknown. `%s` settles it, under a sign-in that may list its versions: `versions: none` is an empty secret, which %s clears, and a version is the value stored. Listing the versions failed: %w",
			why, n.name, n.agentSecrets("secret", "show", n.display), n.clearCommand(), err)
	case versions > 0:
		n.mayHoldValue.Store(true)
		return secretstore.KeptMayHoldValue, fmt.Errorf("%s%s holds %d version(s) now, so it stays: the value may have been stored by this create or another writer. Check it with `%s`, and run `%s` to store it again",
			why, n.name, versions, n.agentSecrets("secret", "show", n.display), n.agentSecrets("secret", "set", n.display))
	case addLost:
		return secretstore.KeptMayHoldValue, fmt.Errorf("%sthe store's answer to the add leaves open whether it stored the value, and %s showed no version when listed, but a late add may still land, so it stays: `%s` shows whether the value is there, `versions: none` being an empty secret, which %s clears",
			why, n.name, n.agentSecrets("secret", "show", n.display), n.clearCommand())
	}
	if err := n.b.deleteOutright(ctx, n.name, secret.GetEtag()); err != nil {
		switch {
		case status.Code(err) == codes.FailedPrecondition || status.Code(err) == codes.Aborted:
			return secretstore.KeptOthers, fmt.Errorf("%s%s changed before cleanup could delete it, so it is left as it is: `%s` shows it. Deleting it failed: %w", why, n.name, n.agentSecrets("secret", "show", n.display), err)
		case gcpDefiniteRefusal(err):
			return secretstore.KeptEmpty, fmt.Errorf("%san empty secret named %s stays in the store: clear it with %s. Deleting it failed: %w", why, n.name, n.clearCommand(), err)
		}
		return n.settleLostDelete(ctx, why, err)
	}
	n.deleted.Store(true)
	return secretstore.DeletedEmpty, nil
}

func (n *newSecret) settleLostDelete(ctx context.Context, why string, deleteErr error) (secretstore.DiscardOutcome, error) {
	lost := why + "the store's answer to the delete leaves open whether it deleted " + n.name
	getCtx, cancel := n.b.deadline.Bound(ctx)
	secret, err := n.b.client.GetSecret(getCtx, &secretmanagerpb.GetSecretRequest{Name: n.name})
	cancel()
	switch {
	case status.Code(err) == codes.NotFound:
		n.deleted.Store(true)
		return secretstore.DeletedEmpty, nil
	case err != nil:
		return secretstore.KeptUnknown, fmt.Errorf("%s, and reading it back failed, so the store may still hold it: `%s` says whether it is there, `versions: none` being this create's empty secret, which %s clears. Deleting it failed: %w; reading it back failed: %v",
			lost, n.agentSecrets("secret", "show", n.display), n.clearCommand(), deleteErr, err)
	case secret.GetLabels()[createLabel] != n.token:
		return secretstore.KeptOthers, fmt.Errorf("%s, and reading it back finds a secret this create did not make (its %s label is not this create's), so it is left as it is: `%s` shows it. Deleting it failed: %w",
			lost, createLabel, n.agentSecrets("secret", "show", n.display), deleteErr)
	}
	versions, err := n.b.countVersions(ctx, n.name)
	switch {
	case err != nil:
		return secretstore.KeptUnknown, fmt.Errorf("%s, and reading it back still finds it, but listing its versions failed, so whether it holds a value is unknown: `%s` says, and only with `versions: none` is it this create's empty secret, which %s then clears. Deleting it failed: %w; listing the versions failed: %v",
			lost, n.agentSecrets("secret", "show", n.display), n.clearCommand(), deleteErr, err)
	case versions > 0:
		n.mayHoldValue.Store(true)
		return secretstore.KeptMayHoldValue, fmt.Errorf("%s, and reading it back finds it, and it holds %d version(s) now, so it stays: another writer may have stored a value. Check it with `%s`, and run `%s` to store yours. Deleting it failed: %w",
			lost, versions, n.agentSecrets("secret", "show", n.display), n.agentSecrets("secret", "set", n.display), deleteErr)
	}
	return secretstore.KeptEmpty, fmt.Errorf("%s, and reading it back still finds it, with no version, so this create's empty secret stays in the store unless a delete the store has not finished lands: `%s` says whether it is there, and %s clears it. Deleting it failed: %w",
		lost, n.agentSecrets("secret", "show", n.display), n.clearCommand(), deleteErr)
}

func (n *newSecret) Unsettled() string {
	switch {
	case n.deleted.Load():
		return fmt.Sprintf("the empty secret %s is deleted, so nothing stays in the store", n.name)
	case n.mayHoldValue.Load():
		return fmt.Sprintf("%s may stay in the store, empty or holding the value: `%s` says which, `versions: none` being an empty secret, which %s clears, and a version the value stored",
			n.name, n.agentSecrets("secret", "show", n.display), n.clearCommand())
	}
	return fmt.Sprintf("the empty secret %s may stay in the store, or another writer may now hold that name. %s shows its labels: only one whose %s label is %s is this create's, and only with `versions: none` from `%s` is it empty and safe to clear with %s",
		n.name, n.b.gcloud("secrets", "describe", n.secretID, "--project", n.b.settings.GCPProject), createLabel, n.token, n.agentSecrets("secret", "show", n.display), n.clearCommand())
}

func (n *newSecret) clearCommand() string {
	return n.b.gcloud("secrets", "delete", n.secretID, "--project", n.b.settings.GCPProject)
}

func (n *newSecret) agentSecrets(words ...string) string { return n.b.agentSecrets(words...) }

func (*newSecret) MadeBeforeValue() bool { return true }

func gcpDefiniteRefusal(err error) bool {
	switch status.Code(err) {
	case codes.InvalidArgument, codes.NotFound, codes.AlreadyExists, codes.PermissionDenied, codes.Unauthenticated,
		codes.ResourceExhausted, codes.FailedPrecondition, codes.OutOfRange, codes.Unimplemented:
		return true
	}
	return false
}
