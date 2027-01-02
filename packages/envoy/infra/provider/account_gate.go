package provider

import (
	"context"

	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi-go-provider/infer"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/infra/accountgate"
)

// AccountGateJob is where and as whom the comparison runs.
type AccountGateJob struct {
	Namespace          string            `pulumi:"namespace"`
	ServiceAccountName string            `pulumi:"serviceAccountName"`
	Image              string            `pulumi:"image"`
	PodLabels          map[string]string `pulumi:"podLabels,optional"`
}

// Annotate describes the type in the schema.
func (*AccountGateJob) Annotate(annotation infer.Annotator) {
	annotation.SetToken("index", "AccountGateJob")
}

// AccountGateStoresJob is the Job that makes the hub's stores. Check refuses one without an image. The schema calls
// the image optional, since an earlier release wrote states without it, and one that cannot be read stops each
// preview and each deploy.
type AccountGateStoresJob struct {
	Namespace string `pulumi:"namespace"`
	Name      string `pulumi:"name"`
	Image     string `pulumi:"image,optional"`
	Hash      string `pulumi:"hash"`
}

// Annotate describes the type in the schema.
func (j *AccountGateStoresJob) Annotate(annotation infer.Annotator) {
	annotation.SetToken("index", "AccountGateStoresJob")
	annotation.Describe(&j.Image, "The image that the Job runs, pinned by digest. A stack has to give it: it is optional only for a state of an earlier release, which has none.")
}

// AccountGateInputs is what a stack says of its hub.
type AccountGateInputs struct {
	Kubeconfig        string                `pulumi:"kubeconfig" provider:"secret"`
	Namespace         string                `pulumi:"namespace"`
	StatefulSetName   string                `pulumi:"statefulSetName"`
	ServiceName       string                `pulumi:"serviceName"`
	Accounts          string                `pulumi:"accounts"`
	FileConfigMapName string                `pulumi:"fileConfigMapName"`
	ChartValuesHash   string                `pulumi:"chartValuesHash,optional"`
	RollPartition     int                   `pulumi:"rollPartition,optional"`
	CompareJob        AccountGateJob        `pulumi:"compareJob"`
	StoresJob         *AccountGateStoresJob `pulumi:"storesJob,optional"`
}

// Annotate describes the type in the schema.
func (i *AccountGateInputs) Annotate(annotation infer.Annotator) {
	annotation.Describe(&i.ChartValuesHash, "The output chartValuesHash of the hub. The stack of a hub with accounts has to give it: it is optional only for a hub without accounts, whose output is not set, and for a state of an earlier release, which has none.")
}

// AccountGateState is the inputs of the last update that passed, the hub's StatefulSet as its comparison
// saw it, and the mark of that comparison's proof.
type AccountGateState struct {
	AccountGateInputs
	PassedUID        string `pulumi:"passedUid,optional"`
	PassedGeneration int    `pulumi:"passedGeneration,optional"`
	PassedRun        string `pulumi:"passedRun,optional"`
}

// AccountGate fails an update in which a server of the hub does not run the accounts of the hub's file.
// It asks in each update, and never in a preview.
type AccountGate struct{}

// Annotate describes the resource in the schema.
func (*AccountGate) Annotate(annotation infer.Annotator) {
	annotation.SetToken("index", "AccountGate")
}

// Check refuses an input that no hub can have. A preview can lack values: a refusal waits for the update only
// where the refused value itself is unknown, and not where another part of the same input is. A failure names its
// input in Reason alone: Pulumi prints the value of a failure's Property, also one that the stack marks as a secret.
func (*AccountGate) Check(ctx context.Context, request infer.CheckRequest) (infer.CheckResponse[AccountGateInputs], error) {
	inputs, failures, err := infer.DefaultCheck[AccountGateInputs](ctx, request.NewInputs)
	if err != nil || len(failures) != 0 {
		return infer.CheckResponse[AccountGateInputs]{Inputs: inputs, Failures: unechoed(failures)}, err
	}
	for _, refusal := range requestOf(inputs).Refusals() {
		refused := request.NewInputs.Get(refusal.Input)
		if refusal.Field != "" && refused.IsMap() {
			refused = refused.AsMap().Get(refusal.Field)
		}
		if !refused.HasComputed() {
			failures = append(failures, p.CheckFailure{Reason: refusal.Input + ": " + refusal.Problem})
		}
	}
	return infer.CheckResponse[AccountGateInputs]{Inputs: inputs, Failures: failures}, nil
}

// Diff makes each update ask.
func (*AccountGate) Diff(context.Context, infer.DiffRequest[AccountGateInputs, AccountGateState]) (infer.DiffResponse, error) {
	return infer.DiffResponse{HasChanges: true}, nil
}

// Create asks for the first time.
func (*AccountGate) Create(ctx context.Context, request infer.CreateRequest[AccountGateInputs]) (infer.CreateResponse[AccountGateState], error) {
	state, err := askAccountGate(ctx, request.Inputs, AccountGateState{}, request.DryRun)
	return infer.CreateResponse[AccountGateState]{ID: request.Name, Output: state}, err
}

// Update asks again. An update that fails keeps the state of the last one that passed.
func (*AccountGate) Update(ctx context.Context, request infer.UpdateRequest[AccountGateInputs, AccountGateState]) (infer.UpdateResponse[AccountGateState], error) {
	state, err := askAccountGate(ctx, request.Inputs, request.State, request.DryRun)
	return infer.UpdateResponse[AccountGateState]{Output: state}, err
}

func requestOf(inputs AccountGateInputs) accountgate.Request {
	job := inputs.CompareJob
	request := accountgate.Request{
		Hub:      accountgate.Hub{Namespace: inputs.Namespace, StatefulSet: inputs.StatefulSetName, Service: inputs.ServiceName},
		Accounts: inputs.Accounts, FileConfigMap: inputs.FileConfigMapName, ChartValues: inputs.ChartValuesHash, RollPartition: inputs.RollPartition,
		Job: accountgate.Job{Namespace: job.Namespace, ServiceAccount: job.ServiceAccountName, Image: job.Image, PodLabels: job.PodLabels},
	}
	if stores := inputs.StoresJob; stores != nil {
		request.Stores = &accountgate.StoresJob{Namespace: stores.Namespace, Name: stores.Name, Image: stores.Image, Hash: stores.Hash}
	}
	return request
}

func askAccountGate(ctx context.Context, inputs AccountGateInputs, last AccountGateState, preview bool) (AccountGateState, error) {
	state := AccountGateState{AccountGateInputs: inputs, PassedUID: last.PassedUID, PassedGeneration: last.PassedGeneration, PassedRun: last.PassedRun}
	if preview {
		return state, nil
	}
	before := accountgate.Passed{UID: last.PassedUID, Generation: int64(last.PassedGeneration), Run: last.PassedRun}
	if stores := requestOf(last.AccountGateInputs).Stores; stores != nil {
		before.Stores = *stores
	}
	passed, err := accountgate.Gate(ctx, inputs.Kubeconfig, requestOf(inputs), before, clock.Real(), p.GetLogger(ctx).Info)
	if err != nil {
		return AccountGateState{}, err
	}
	state.PassedUID, state.PassedGeneration, state.PassedRun = passed.UID, int(passed.Generation), passed.Run
	return state, nil
}
