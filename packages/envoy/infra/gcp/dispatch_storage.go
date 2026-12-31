package gcp

import (
	"fmt"
	"strings"
	"time"

	"github.com/pulumi/pulumi-gcp/sdk/v10/go/gcp/projects"
	"github.com/pulumi/pulumi-gcp/sdk/v10/go/gcp/storage"
	corev1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/core/v1"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi/internals"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/dispatch/files"
)

type dispatchFileStore struct {
	bucket pulumi.StringInput
	grant  *storage.BucketIAMMember
}

func validateDispatchStorage(args *DispatchArgs) error {
	if args.EnableFileStore && args.FileStoreBucket != nil {
		return core.InputErrorf("fileStoreBucket", "fileStoreBucket names an externally owned bucket, so set it without enableFileStore")
	}
	return validateDispatchDatabaseBackup(args.DatabaseBackup)
}

func newDispatchFileStore(ctx *pulumi.Context, comp *Dispatch, dispatch string, args *DispatchArgs, s dispatchSettings, database *dispatchDatabase, uid pulumi.StringOutput) (dispatchFileStore, error) {
	if args.FileStoreBucket != nil {
		bucket := refuseDispatchSeed(args.FileStoreBucket, dispatch, "fileStoreBucket").ApplyT(func(name string) (string, error) {
			if err := files.CheckGCSBucket(name); err != nil {
				return "", core.InputErrorf("fileStoreBucket", "fileStoreBucket must be a bare Cloud Storage bucket name: %w", err)
			}
			return name, nil
		}).(pulumi.StringOutput)
		return dispatchFileStore{bucket: bucket}, nil
	}
	if !args.EnableFileStore {
		return dispatchFileStore{}, nil
	}
	name := s.hostname + "-files"
	bucket, err := newDispatchProtectedBucket(ctx, comp, name, s.region, database.projectID, nil)
	if err != nil {
		return dispatchFileStore{}, err
	}
	role, err := newDispatchStorageRole(ctx, comp, name+"-objects", database.projectID, "Dispatch upload objects", "storage.objects.create", "storage.objects.get")
	if err != nil {
		return dispatchFileStore{}, err
	}
	grant, err := newDispatchBucketGrant(ctx, comp, name+"-access", bucket.Name, files.Key(""), role.Name, dispatchUIDPrincipal(database.poolRoot, uid))
	if err != nil {
		return dispatchFileStore{}, err
	}
	return dispatchFileStore{bucket: bucket.Name, grant: grant}, nil
}

func (s dispatchFileStore) appendEnv(env corev1.EnvVarArray) corev1.EnvVarArray {
	if s.bucket == nil {
		return env
	}
	return append(env, corev1.EnvVarArgs{
		Name:  pulumi.String("DISPATCH_FILE_STORE_BUCKET"),
		Value: pulumi.Sprintf("%s%s", files.GCSScheme, s.bucket),
	})
}

func newDispatchProtectedBucket(ctx *pulumi.Context, comp *Dispatch, name, region string, project pulumi.StringOutput, lifecycle storage.BucketLifecycleRuleArrayInput) (*storage.Bucket, error) {
	return storage.NewBucket(ctx, name, &storage.BucketArgs{
		Project:                  project,
		Location:                 pulumi.String(region),
		UniformBucketLevelAccess: pulumi.Bool(true),
		PublicAccessPrevention:   pulumi.String("enforced"),
		LifecycleRules:           lifecycle,
	}, pulumi.Parent(comp), pulumi.Protect(true), pulumi.RetainOnDelete(true))
}

func newDispatchStorageRole(ctx *pulumi.Context, comp *Dispatch, name string, project pulumi.StringOutput, title string, permissions ...string) (*projects.IAMCustomRole, error) {
	return projects.NewIAMCustomRole(ctx, name, &projects.IAMCustomRoleArgs{
		Project:     project,
		RoleId:      pulumi.String(strings.ReplaceAll(name, "-", "_")),
		Title:       pulumi.String(title),
		Permissions: pulumi.ToStringArray(permissions),
	}, pulumi.Parent(comp))
}

func newDispatchBucketGrant(ctx *pulumi.Context, comp *Dispatch, name string, bucket pulumi.StringOutput, prefix string, role, member pulumi.StringInput) (*storage.BucketIAMMember, error) {
	urn, err := internals.UnsafeAwaitOutput(ctx.Context(), comp.URN())
	if err != nil {
		return nil, fmt.Errorf("read the Dispatch component URN for bucket grant %s: %w", name, err)
	}
	if !urn.Known || urn.Value == pulumi.URN("") {
		return nil, fmt.Errorf("the Dispatch component URN is unknown for bucket grant %s", name)
	}
	hookName := fmt.Sprintf("%s/%s-role-propagation", urn.Value, name)
	hook, err := ctx.RegisterErrorHook(hookName, func(args *pulumi.ErrorHookArgs) (bool, error) {
		if ctx.DryRun() {
			return false, nil
		}
		delay := dispatchBucketRoleRetryDelay(args)
		if delay == 0 {
			return false, nil
		}
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-timer.C:
			return true, nil
		case <-ctx.Context().Done():
			return false, ctx.Context().Err()
		}
	})
	if err != nil {
		return nil, err
	}
	args := &storage.BucketIAMMemberArgs{Bucket: bucket, Role: role, Member: member}
	if prefix != "" {
		args.Condition = &storage.BucketIAMMemberConditionArgs{
			Title: pulumi.String(name),
			Expression: bucket.ApplyT(func(bucket string) string {
				return fmt.Sprintf(`resource.name.startsWith(%q)`, "projects/_/buckets/"+bucket+"/objects/"+prefix)
			}).(pulumi.StringOutput),
		}
	}
	return storage.NewBucketIAMMember(ctx, name, args, pulumi.Parent(comp),
		pulumi.ResourceHooks(&pulumi.ResourceHookBinding{OnError: []*pulumi.ErrorHook{hook}}))
}

func dispatchBucketRoleRetryDelay(args *pulumi.ErrorHookArgs) time.Duration {
	const maxRetries = 12
	attempt := len(args.Errors)
	role := args.NewInputs["role"]
	if args.FailedOperation != "create" || attempt == 0 || attempt > maxRetries || !role.IsString() {
		return 0
	}
	// IAM can return the role before Cloud Storage can use it in a bucket policy.
	const prefix = "Error 400: Role "
	const suffix = " does not exist in the resource's hierarchy"
	roleName := role.StringValue()
	if !strings.Contains(args.Errors[0], prefix+"("+roleName+")"+suffix) &&
		!strings.Contains(args.Errors[0], prefix+roleName+suffix) {
		return 0
	}
	return min(time.Second<<attempt, 30*time.Second)
}

func dispatchUIDPrincipal(pool, uid pulumi.StringOutput) pulumi.StringOutput {
	return pulumi.Sprintf("%s/kubernetes.serviceaccount.uid/%s", pool, uid)
}
