package main

import (
	"strings"
	"testing"
)

func receiptCurrencyRequest(f *receiptStorage, result string, sequence int64) {
	bucket := map[string]string{"result": result, "entry": receiptGenCenter}
	if result == "superseded" {
		delete(bucket, "entry")
		f.centralCommit = strings.Repeat("c", 40)
	}
	f.centralReceipt["buckets"] = map[string]any{"us-central1": bucket}
	f.centralSequence = sequence
}

func TestCodegraphTerminalReceiptCurrencyHonoursEveryIndexsWithdrawal(t *testing.T) {
	for _, row := range []struct {
		name, result  string
		sequence      int64
		westWithdraws string
		want          string
	}{
		{"superseded by a generation West withdraws", "superseded", 8, receiptGenCenter, "unresolved"},
		{"skipped at a generation West withdraws", "skipped", 7, receiptGenCenter, "unresolved"},
		{"superseded by a generation no index withdraws", "superseded", 8, unionOtherGeneration, "superseded"},
		{"skipped at a generation no index withdraws", "skipped", 7, unionOtherGeneration, "skipped"},
		{"the Job's own ok stays per bucket", "ok", 7, receiptGenCenter, "ok"},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newReceiptStorage(t)
			receiptCurrencyRequest(f, row.result, row.sequence)
			f.westWithdrawn = []string{row.westWithdraws}
			result, err := f.backend.RunResult(t.Context(), receiptRequest())
			if err != nil || result == nil {
				t.Fatalf("receipt observation = %+v, %v", result, err)
			}
			if central := result.Buckets["us-central1"]; central.Result != row.want || (row.want != "unresolved" && central.Reason != "") {
				t.Errorf("Central %s receipt with West's index withdrawing %s = %+v; want %s, with no reason unless unresolved", row.result, row.westWithdraws, central, row.want)
			}
			if west := result.Buckets["us-west1"]; west.Result != "ok" {
				t.Errorf("West = %+v; want ok", west)
			}
		})
	}
}

func TestCodegraphTerminalReceiptCurrencyCountsAPartlyReadIndex(t *testing.T) {
	for _, row := range []struct {
		name          string
		westWithdraws string
		want          string
	}{
		{"its parsed withdrawal counts", receiptGenCenter, "unresolved"},
		{"its read is reported", unionOtherGeneration, "superseded"},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newReceiptStorage(t)
			receiptCurrencyRequest(f, "superseded", 8)
			whole := string(unionIndexBody(t, []string{row.westWithdraws},
				unionEntry(receiptGenWest, receiptCommit, 7, false),
				unionEntry(unionOtherGeneration, receiptCommit, 6, false)))
			cut := strings.LastIndex(whole, `{"commit"`)
			if cut < 0 {
				t.Fatal("fixture index has no second entry to cut")
			}
			f.westIndexBody = []byte(whole[:cut+len(`{"commit":"cc`)])
			result, err := f.backend.RunResult(t.Context(), receiptRequest())
			if err != nil || result == nil {
				t.Fatalf("receipt observation = %+v, %v", result, err)
			}
			reason := "index-partial: gs://" + receiptWest + "/" + receiptIndexRoot + "index.json"
			central := result.Buckets["us-central1"]
			if central.Result != row.want {
				t.Errorf("Central superseded receipt beside West's partly read index withdrawing %s = %+v; want %s", row.westWithdraws, central, row.want)
			}
			if row.want == "superseded" && central.Reason != reason {
				t.Errorf("Central superseded reason = %q; want %q", central.Reason, reason)
			}
			if west := result.Buckets["us-west1"]; west.Result != "unresolved" || !strings.HasSuffix(west.Reason, ": "+reason) {
				t.Errorf("West beside its own partly read index = %+v; want unresolved with the typed reason %q and no read text", west, reason)
			}
		})
	}
}
