-- The outbox validates rows before delivery and retries a row it cannot decode.
--
-- It carries no way back: a forward merge no longer needs this review request.
delete from outbox
where kind = 'merge_forward' and payload->>'step' = 'review';
