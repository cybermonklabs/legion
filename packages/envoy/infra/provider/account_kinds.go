package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"time"

	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi-go-provider/infer"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/infra/accountgate"
)

// AccountTimesLookInputs is the hub, and where and as whom the Job runs that looks at its servers.
type AccountTimesLookInputs struct {
	Kubeconfig      string         `pulumi:"kubeconfig" provider:"secret"`
	Namespace       string         `pulumi:"namespace"`
	StatefulSetName string         `pulumi:"statefulSetName"`
	ServiceName     string         `pulumi:"serviceName"`
	Job             AccountGateJob `pulumi:"job"`
}

func (i AccountTimesLookInputs) hub() accountgate.Hub {
	return accountgate.Hub{Namespace: i.Namespace, StatefulSet: i.StatefulSetName, Service: i.ServiceName}
}

// AccountKindsShownInputs is a hub and one of its login programs.
type AccountKindsShownInputs struct {
	AccountTimesLookInputs
	Program string `pulumi:"program"`
}

func (i AccountKindsShownInputs) request() accountgate.KindsRequest {
	return accountgate.KindsRequest{Hub: i.hub(), Job: i.Job.job(), Program: i.Program}
}

// AccountKindsGateInputs is what a stack says of a login program and gives its copies.
type AccountKindsGateInputs struct {
	AccountKindsShownInputs
	Kinds              string             `pulumi:"kinds"`
	OffersNative       bool               `pulumi:"offersNative"`
	AdmitsSharedLogins bool               `pulumi:"admitsSharedLogins"`
	RolloutSeconds     int                `pulumi:"rolloutSeconds,optional"`
	NewPathKinds       []string           `pulumi:"newPathKinds,optional"`
	UsesRoleService    bool               `pulumi:"usesRoleService,optional"`
	NativeSessionsJob  *NativeSessionsJob `pulumi:"nativeSessionsJob,optional"`
}

// NativeSessionsJob is the Job that prints how many sessions are on native. PodTemplate is the JSON of a
// Kubernetes PodTemplateSpec.
type NativeSessionsJob struct {
	Namespace   string `pulumi:"namespace"`
	PodTemplate string `pulumi:"podTemplate"`
}

// Annotate describes the type in the schema.
func (*NativeSessionsJob) Annotate(annotation infer.Annotator) {
	annotation.SetToken("index", "NativeSessionsJob")
}

func (i AccountKindsGateInputs) request() (accountgate.KindsRequest, error) {
	request := i.AccountKindsShownInputs.request()
	request.Kinds, request.OffersNative, request.AdmitsSharedLogins = i.Kinds, i.OffersNative, i.AdmitsSharedLogins
	request.Rollout, request.NewPathKinds, request.UsesRoleService = time.Duration(i.RolloutSeconds)*time.Second, i.NewPathKinds, i.UsesRoleService
	if i.NativeSessionsJob == nil {
		return request, nil
	}
	request.NativeSessions = &accountgate.SessionsJob{Namespace: i.NativeSessionsJob.Namespace}
	template := json.NewDecoder(bytes.NewReader([]byte(i.NativeSessionsJob.PodTemplate)))
	template.DisallowUnknownFields()
	if err := template.Decode(&request.NativeSessions.Pod); err != nil {
		return request, fmt.Errorf("its podTemplate is not the JSON of a PodTemplateSpec: %w", err)
	}
	return request, nil
}

type inEachUpdate[I any] struct {
	ask func(ctx context.Context, inputs I) error
}

// Diff makes each update ask.
func (inEachUpdate[I]) Diff(context.Context, infer.DiffRequest[I, I]) (infer.DiffResponse, error) {
	return infer.DiffResponse{HasChanges: true}, nil
}

// Create asks for the first time.
func (r inEachUpdate[I]) Create(ctx context.Context, request infer.CreateRequest[I]) (infer.CreateResponse[I], error) {
	response := infer.CreateResponse[I]{ID: request.Name, Output: request.Inputs}
	if request.DryRun {
		return response, nil
	}
	return response, r.ask(ctx, request.Inputs)
}

// Update asks again.
func (r inEachUpdate[I]) Update(ctx context.Context, request infer.UpdateRequest[I, I]) (infer.UpdateResponse[I], error) {
	response := infer.UpdateResponse[I]{Output: request.Inputs}
	if request.DryRun {
		return response, nil
	}
	return response, r.ask(ctx, request.Inputs)
}

// AccountKindsGate fails an update that would give the copies of a login program a setting of the kinds
// for which the hub's servers and connections are not ready. The login program's Deployment depends on it.
// It asks in each update, and never in a preview.
type AccountKindsGate struct {
	inEachUpdate[AccountKindsGateInputs]
}

// NewAccountKindsGate is the resource as the provider serves it. start is the one of the provider's
// NewAccountTimesLook.
func NewAccountKindsGate(start *accountgate.Start) *AccountKindsGate {
	return &AccountKindsGate{inEachUpdate[AccountKindsGateInputs]{func(ctx context.Context, inputs AccountKindsGateInputs) error {
		request, err := inputs.request()
		if err != nil {
			return err
		}
		return accountgate.KindsGate(ctx, inputs.Kubeconfig, request, start, clock.Real(), p.GetLogger(ctx).Info)
	}}}
}

// Annotate describes the resource in the schema.
func (*AccountKindsGate) Annotate(annotation infer.Annotator) {
	annotation.SetToken("index", "AccountKindsGate")
}

// Check refuses an input that no login program can have.
func (*AccountKindsGate) Check(ctx context.Context, request infer.CheckRequest) (infer.CheckResponse[AccountKindsGateInputs], error) {
	return checked(ctx, request, func(inputs AccountKindsGateInputs) []accountgate.Refusal {
		asked, err := inputs.request()
		if err != nil {
			return []accountgate.Refusal{{Input: "nativeSessionsJob", Problem: err.Error()}}
		}
		return asked.Refusals()
	})
}

// Diff makes each update ask. Another program, or the program of another hub, is another resource, so that
// the end of this one takes its record away.
func (*AccountKindsGate) Diff(_ context.Context, request infer.DiffRequest[AccountKindsGateInputs, AccountKindsGateInputs]) (infer.DiffResponse, error) {
	replaces := map[string]p.PropertyDiff{}
	for input, same := range map[string]bool{
		"program":         request.Inputs.Program == request.State.Program,
		"namespace":       request.Inputs.Namespace == request.State.Namespace,
		"statefulSetName": request.Inputs.StatefulSetName == request.State.StatefulSetName,
	} {
		if !same {
			replaces[input] = p.PropertyDiff{Kind: p.UpdateReplace, InputDiff: true}
		}
	}
	return infer.DiffResponse{HasChanges: true, DetailedDiff: replaces}, nil
}

// Delete takes away what the hub's namespace holds of a login program that left the stack.
func (*AccountKindsGate) Delete(ctx context.Context, request infer.DeleteRequest[AccountKindsGateInputs]) (infer.DeleteResponse, error) {
	state := request.State
	return infer.DeleteResponse{}, accountgate.KindsForget(ctx, state.Kubeconfig, state.hub(), state.Program, clock.Real())
}

// AccountKindsShown waits, after an update of a login program's Deployment, until each copy shows the
// setting of the kinds that AccountKindsGate let go. It fails no update for a copy that does not.
type AccountKindsShown struct {
	inEachUpdate[AccountKindsShownInputs]
}

// NewAccountKindsShown is the resource as the provider serves it.
func NewAccountKindsShown() *AccountKindsShown {
	return &AccountKindsShown{inEachUpdate[AccountKindsShownInputs]{func(ctx context.Context, inputs AccountKindsShownInputs) error {
		return accountgate.KindsShown(ctx, inputs.Kubeconfig, inputs.request(), clock.Real(), p.GetLogger(ctx).Info)
	}}}
}

// Annotate describes the resource in the schema.
func (*AccountKindsShown) Annotate(annotation infer.Annotator) {
	annotation.SetToken("index", "AccountKindsShown")
}

// Check refuses an input that no login program can have.
func (*AccountKindsShown) Check(ctx context.Context, request infer.CheckRequest) (infer.CheckResponse[AccountKindsShownInputs], error) {
	return checked(ctx, request, func(inputs AccountKindsShownInputs) []accountgate.Refusal { return inputs.request().Refusals() })
}

// AccountTimesLook writes down, before an update of the hub, the times at which a running copy of a login
// program will let a kind of client change over. The hub depends on it. It fails no update for a server that
// does not answer.
type AccountTimesLook struct {
	inEachUpdate[AccountTimesLookInputs]
}

// NewAccountTimesLook is the resource as the provider serves it. It fills start.
func NewAccountTimesLook(start *accountgate.Start) *AccountTimesLook {
	return &AccountTimesLook{inEachUpdate[AccountTimesLookInputs]{func(ctx context.Context, inputs AccountTimesLookInputs) error {
		return accountgate.TimesLook(ctx, inputs.Kubeconfig, inputs.hub(), inputs.Job.job(), start, clock.Real(), p.GetLogger(ctx).Info)
	}}}
}

// Annotate describes the resource in the schema.
func (*AccountTimesLook) Annotate(annotation infer.Annotator) {
	annotation.SetToken("index", "AccountTimesLook")
}

// Check refuses a Job that no cluster can run.
func (*AccountTimesLook) Check(ctx context.Context, request infer.CheckRequest) (infer.CheckResponse[AccountTimesLookInputs], error) {
	return checked(ctx, request, func(inputs AccountTimesLookInputs) []accountgate.Refusal { return inputs.Job.job().Refusals() })
}
