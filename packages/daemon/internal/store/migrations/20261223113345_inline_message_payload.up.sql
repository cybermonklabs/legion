-- A retry must send the same body under the same key, even if an earlier answer was lost.
update outbox set payload = payload - 'artifact'
where kind = 'dispatch_message' and payload ? 'artifact';
