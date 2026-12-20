-- 20261207014407_pull_request_window_facts_approval_check.up.sql — the merge window's read of the
-- approval check at a pull request's head, and the read a settlement of that head asks for.
--
-- Where DISPATCH_MERGE_WINDOW_APPROVAL_CHECK and DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID name the
-- deployment's approval check, the window reconcile reads, in the same GraphQL fields as a pull
-- request's reviews (delivery.WindowReconcile.WithApprovalCheck), GitHub's check suites of that
-- App at the head's last commit and each suite's latest run of the check, each with its own App
-- and commit. A run counts only where the answer itself names the App, the head and the check's
-- name (delivery.windowApprovalCheckOf), and in a repository whose rules require the check
-- (mergewindow.Ready's check mode) approval is that run, concluded success. The reconcile writes
-- the first seven columns in the write that writes head_sha, under the same fence against events
-- (delivery.WindowReconcile.writePull), and only from an answer that is a read of the check:
--   approval_check_head          the head that read was at; null while no read of this release has
--                                answered one.
--   approval_check_name          the check's name it read, so a read of another name is no read of
--                                the configured one.
--   approval_check_run_id        GitHub's id of the newest run that counts, null where the read
--                                found none.
--   approval_check_app_id        the App GitHub's answer names for that run's suite.
--   approval_check_conclusion    GitHub's conclusion of that run, lower-cased (success, failure,
--                                ...), null while the run has not completed.
--   approval_check_completed_at  when that run completed, null while it has not.
--   approval_check_answered      the greatest run id of the check's name that a read has answered,
--                                null while none has; only writePull writes it, raising it to the
--                                greatest id the head's checks named before the read began, so a
--                                read answers those runs only where the head's checks did not
--                                change during the read (delivery.windowApprovalCheckOvertaken).
-- An answer GitHub refused a part of, or whose last commit is not the head, writes none of them and
-- adds approval_check to unread instead; a read that answers clears it.
-- The other two are written by the intake (delivery.recordWindowChecks) when a checks settlement
-- at the facts row's head, in a repository in check mode, names a run of the check whose id is
-- greater than approval_check_asked and that the stored read does not hold; no read writes
-- approval_check_asked:
--   approval_check_asked         the greatest run id a settlement asked a read for; a settlement of
--                                an id no greater asks nothing, so each run id asks at most once.
--   approval_check_asked_at      when the last ask was recorded, null once a read of the open pull
--                                request that began after it, or the refresh that took it
--                                (delivery.WindowReconcile.Refresh), ended it; either adds
--                                approval_check to unread where no read answered it. An event that
--                                fenced that read off stamps it again.
-- The ask moves no updated_at, so it fences no read. The window reads the read only at the head
-- row's head (delivery.readWindowPullRequests). It writes nothing in pull_request_heads.
--
-- The columns are nullable with no default and no check, so the ALTER writes only the catalog.
-- It reads and rewrites no rows. The migration holds the table lock through commit.
-- The runner's lock_timeout (pgmigrate.LockTimeout, 5 s) bounds the wait for the lock.
-- Every row holds null, which is what the release before this one leaves: it names its own
-- columns of the table in every write and keeps the unread names it does not know, so it serves on
-- this schema, and a rollback finds the columns unread. A row such a release writes keeps this
-- release's last read as it was, and the window reads that read only at the head it was made at,
-- so a push such a release records leaves it a read of an older head, never one of the new head.
alter table pull_request_window_facts
    add column approval_check_head text,
    add column approval_check_name text,
    add column approval_check_run_id bigint,
    add column approval_check_app_id bigint,
    add column approval_check_conclusion text,
    add column approval_check_completed_at timestamptz,
    add column approval_check_answered bigint,
    add column approval_check_asked bigint,
    add column approval_check_asked_at timestamptz;
