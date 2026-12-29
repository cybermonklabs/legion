package api

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/searchcorpus"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type asOfSyntheticCounts = searchcorpus.SyntheticCounts

var asOfProductionCounts = asOfSyntheticCounts{
	Projects: 22, Issues: 13_493,
	Documents: 30_417, Files: 29_870, Images: 5_377,
	Versions: 321_077, VersionedDocuments: 26_714,
	IssueComments: 146_936, DocumentComments: 861,
	Messages: 29_642, MessageAnswers: 2_716,
	Asks: 10_388, AskAnswers: 6_647, AskEdits: 5_268, AskResolutions: 3_613,
	IssueUpdates: 99_681, IssueCloses: 10_585, IssueClaims: 16_941, IssueReleases: 7_222,
	Results: 209_287, ChildStatuses: 70_343, Handoffs: 46_995,
	IssueWindows: 13_490, DocumentWindows: 1_280_668, CommentWindows: 279_605,
	MessageWindows: 56_166, AskWindows: 17_717,
}

func buildAsOfSyntheticCorpus(t *testing.T, database *store.Store, counts asOfSyntheticCounts, memory string, workers int) []string {
	t.Helper()
	steps, err := searchcorpus.BuildSyntheticCorpus(t.Context(), database, counts, memory, workers, func(cut asof.Cut) {
		fillTextVersionsPast(t, database, cut)
	}, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	return steps
}

func asOfSyntheticFinish(t *testing.T, database *store.Store, memory string, workers int) []string {
	t.Helper()
	steps, err := searchcorpus.AsOfSyntheticFinish(t.Context(), database, memory, workers)
	if err != nil {
		t.Fatal(err)
	}
	return steps
}
