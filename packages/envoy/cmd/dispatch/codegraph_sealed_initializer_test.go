package main

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/codegraphsched"
)

func (p *initializerReceiptPorts) ReadState(ctx context.Context, chain codegraphsched.Chain) ([2]codegraphsched.BucketState, error) {
	if chain.InitializerReadback != nil && string(chain.InitializerReadback.JobManifest) == "{}" {
		chain.InitializerReadback = nil
	}
	return p.codegraphBackend.ReadState(ctx, chain)
}

func TestCodegraphSavedInitializerRejectsInvalidBucketSeal(t *testing.T) {
	t.Parallel()
	f := newMaintenanceReceiptRecovery(t, codegraphsched.KindInitializeIndex)
	b := f.ports.codegraphBackend
	f.setPairIndexStatus(b.config.test, http.StatusOK)
	read := func(request codegraphsched.JobRequest) ([2]codegraphsched.BucketState, error) {
		return b.ReadState(t.Context(), codegraphsched.Chain{
			ID: request.ChainID, Source: request.Source, Engine: request.Engine, InitializerReadback: &request,
		})
	}
	for _, name := range []string{"missing", "malformed", "unbound", "repository-mismatch", "ambiguous-bucket-flag"} {
		t.Run(name, func(t *testing.T) {
			request := f.request
			switch name {
			case "missing":
				request.JobManifest = nil
			case "malformed":
				request.JobManifest = json.RawMessage(`{"spec":`)
			case "unbound":
				request.JobUID = ""
			case "repository-mismatch":
				request.Source.RepositoryID++
			case "ambiguous-bucket-flag":
				job, err := b.sealedJob(request)
				if err != nil {
					t.Fatal(err)
				}
				container := &job.Spec.Template.Spec.Containers[0]
				container.Args = append(container.Args, "--test-buckets=us-central1="+receiptCenter+",us-west1="+receiptWest)
				delete(job.Annotations, codegraphJobSpecAnnotation)
				digest, err := codegraphSealedManifestHash(job)
				if err != nil {
					t.Fatal(err)
				}
				job.Annotations[codegraphJobSpecAnnotation] = digest
				request.JobManifest, err = json.Marshal(job)
				if err != nil {
					t.Fatal(err)
				}
			}
			if state, err := read(request); err == nil || state[0].Readable || state[1].Readable {
				t.Fatalf("invalid initializer seal reached readable index state: %+v, %v", state, err)
			}
			if west, central := f.buckets[receiptWest].indexReads.Load(), f.buckets[receiptCenter].indexReads.Load(); west != 0 || central != 0 {
				t.Fatalf("invalid initializer seal accessed sealed indexes: West=%d Central=%d", west, central)
			}
		})
	}
	state, err := read(f.request)
	if err != nil || !state[0].Readable || state[0].IndexMissing || !state[1].Readable || state[1].IndexMissing {
		t.Fatalf("valid initializer seal did not read both indexes: %+v, %v", state, err)
	}
}
