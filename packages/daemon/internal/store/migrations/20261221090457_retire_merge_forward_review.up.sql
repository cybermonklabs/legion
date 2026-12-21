-- The outbox validates rows before delivery and retries a row it cannot decode. A forward merge no
-- longer asks the reviewer, so a queued merge-forward request of the review step is deleted.
--
-- The way back, run with the daemons stopped in one transaction, deletes only this version row: the
-- release before decodes every row this migration leaves, and the deleted requests are not
-- restored.
--
-- begin;
-- delete from schema_version where version = 20261221090457;
-- commit;
delete from outbox
where kind = 'merge_forward' and payload->>'step' = 'review';
