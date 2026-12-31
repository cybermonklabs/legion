package waysback

import "testing"

// Tester r3 probe (scratch, not for the PR), T32: a header that asks for a restore from a backup,
// naming neither the database, a dump nor a clone, asks for a restore.
func TestTesterProbeARestoreFromABackupAloneAsksForARestore(t *testing.T) {
	sql := "-- It carries no way back: going back needs a restore from the backup taken before it applied.\nselect 1;\n"
	if sentence, asks := asksForRestore(sql); !asks {
		t.Fatalf("asksForRestore = %q, false; want the sentence that asks for a restore from the backup", sentence)
	}
	control := "-- It carries no way back: rolling the image back needs no restore of the database.\nselect 1;\n"
	if sentence, asks := asksForRestore(control); asks {
		t.Fatalf("asksForRestore = %q, true; want false for a header that says no restore is needed", sentence)
	}
}
