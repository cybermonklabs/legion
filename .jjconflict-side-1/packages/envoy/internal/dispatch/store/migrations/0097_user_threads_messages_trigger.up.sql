-- 0097_user_threads_messages_trigger.up.sql
-- replaces: 0097_user_threads_messages_trigger.up.sql sha256:66ea0f16a81bbeb626f418b31c7a63a50ed4d78e12a96c58d4b42af77e5a1ee6
-- LEGION-687: an issue message thread a person wrote in reaches the Replies page like a comment
-- thread. Attaches user_threads_message (0095) in a migration of its own, so the transaction holds
-- messages' lock alone (0075's precedent).
--
-- Migrations `0095_user_threads` through `0099_user_threads_catch_up` build `user_threads`, the
-- table behind the Inbox's Reply rows. Migrations `20261105093500` through `20261105093503` added
-- its dismissal mark and the two indexes the Inbox list and the Dismissed view read. Each trigger
-- has its own migration. The trigger's `SHARE ROW EXCLUSIVE` lock makes writes to its table wait;
-- reads do not.
--
-- replaces: 0097_user_threads_messages_trigger.up.sql sha256:5b313cea5a05ab0f0ff39254ffaa40d9c3c2a952f95e7fc59352e6dc299165f9
-- `0095`–`0097` create functions and triggers and refuse or rewrite
-- no row, and `0098` and `0099` write only the table `0095` creates.
create trigger user_threads_message after insert on messages
  for each row execute function user_threads_message();
