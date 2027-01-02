package hooks

import (
	"context"
	"time"
)

func init() {
	register(Duty{
		Name:  "session-end",
		Short: "Mark the Codex session ended (SessionEnd)",
		Hosts: []Host{Codex},
		Run:   codexSessionEnd,
	})
}

var codexEndInputSchema = []zodField{{Key: "session_id", Min: 1}}

type endedRecord struct {
	file   string
	shared bool
	record *codexSessionRecord
}

func codexSessionEnd(ctx context.Context, run *Invocation) int {
	value, err := run.ParseInput()
	if err != nil {
		return run.codexCrash(err)
	}
	object, err := parseZodObject(value, codexEndInputSchema)
	if err != nil {
		return run.codexCrash(err)
	}
	session, _ := optionalString(object, "session_id")
	if err := run.endCodexSession(ctx, session); err != nil {
		return run.codexCrash(err)
	}
	return 0
}

func (r *Invocation) endCodexSession(ctx context.Context, session string) error {
	pd, ok := r.PluginDataDirectory(Codex)
	if !ok {
		return nil
	}
	pid := r.CodexProcessID()
	deadline := hookDeadline(sessionEndHookTimeout)
	files := []endedRecord{{file: codexSessionRecordFile(pd, pid)}}
	if threadIDShape(session) {
		file, err := sharedCodexRecordFile(pd, pid, session)
		if err != nil {
			return err
		}
		files = append(files, endedRecord{file: file, shared: true})
	}
	records := []endedRecord{}
	for _, each := range files {
		record, err := readCodexSessionRecord(each.file)
		if err != nil {
			return err
		}
		if record == nil {
			continue
		}
		if !each.shared || record.SessionID == session {
			each.record = record
			records = append(records, each)
		}
	}
	if len(records) == 0 {
		return nil
	}
	readMs := max(psTimeout, r.timeLeft(deadline)-hookWrites)
	started, failure := r.ProcessStarted(ctx, pid, readMs)
	if started == "" {
		r.ErrRaw("envoy: the end of session " + session + " was not marked, because the start of codex process " + itoa(pid) + " cannot be read (" + failure + ")\n")
		return nil
	}
	for _, each := range records {
		if !recordOfProcess(each.record, started) {
			continue
		}
		if each.shared {
			if each.record.Generation != nil {
				if err := markSharedCodexThreadEnded(each.file, *each.record.Generation); err != nil {
					return err
				}
			}
		} else if err := markSessionEnded(pd, pid, session, time.Now()); err != nil {
			return err
		}
	}
	return nil
}
