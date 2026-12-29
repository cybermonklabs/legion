-- pgmigrate:non-transactional
-- Published sets from before the Verification-basis stamp, including inserts
-- by the previous build during a roll. The settler reads only this index's
-- rows and stamps them once. Ordinary publications are tracked per issue.
create index concurrently if not exists check_state_sets_verification_unstamped
  on check_state_sets (issue_key) where verification_serial is null;
