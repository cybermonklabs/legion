-- The pause-hold sweep reads standing or recently ended holds, and older holds whose
-- resumes still affect an update round. The resume lookup is by project and issue.
-- The latest pause end is read in descending end-time order.
--
-- Way back: the preceding daemon does not need these indexes. With the daemon stopped:
--
-- begin;
-- drop statistics if exists pause_holds_project_end;
-- drop index if exists pause_holds_recent_end;
-- drop index if exists pause_holds_pause_issue;
-- drop index if exists pause_resumes_issue;
-- drop index if exists pause_resumes_late;
-- drop index if exists pause_resumes_queued;
-- drop index if exists pause_resumes_owed;
-- drop index if exists pauses_latest_end;
-- delete from schema_version where version = 20261211095649;
-- commit;
create statistics pause_holds_project_end (mcv) on project, ended_at from project_pause_pod_holds;
create index pause_holds_recent_end on project_pause_pod_holds (project, ended_at) where ended_at is not null;
create index pause_holds_pause_issue on project_pause_pod_holds (pause_id, issue);
create index pause_resumes_issue on pod_resumes (project, issue, pause_id) where pause_id is not null;
create index pause_resumes_late on pod_resumes (project, clock_at, pause_id, issue) where pause_id is not null;
create index pause_resumes_queued on pod_resumes (project, pause_id, issue)
  where pause_id is not null and queued and first_turn_at is null and closed_at is null;
create index pause_resumes_owed on pod_resumes (project, pause_id, issue)
  where pause_id is not null and first_turn_at is null and closed_at is null and pod_ready_at is null;
create index pauses_latest_end on project_pauses (project, ended_at desc, id) where ended_at is not null;
