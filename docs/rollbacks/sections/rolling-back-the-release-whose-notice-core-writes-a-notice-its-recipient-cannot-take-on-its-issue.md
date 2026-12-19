# Rolling back the release whose notice core writes a notice its recipient cannot take on its issue

This release writes a notice its recipient cannot take on its issue as a Dispatch message, with one alert, and gives it to no other agent, the controller included.
The message's outbox row carries a new field, `notice`, beside its `body`: the notice core's id of the notice it writes (`outbox/<row>`), so that Dispatch refusing the message for good queues no message-refused notice, which the core would write on the same issue in turn.
An earlier release decodes an outbox payload strictly (`DisallowUnknownFields` in `record/outbox.go`) and does not know the field, so a message still queued at the rollback fails on its backoff for ever, and the issue never gets it.
Run this with the daemon stopped, before the earlier image is pinned:

```sql
update outbox set payload = payload - 'notice' where kind = 'dispatch_message' and payload ? 'notice';
```

The strip costs the message nothing: its `body` is the text it posts.
An earlier release that Dispatch refuses such a message for good tells the issue's architect, as it tells it of any refused message.
This change writes no column and runs no migration, so no dump and no `alter table` belong here.
