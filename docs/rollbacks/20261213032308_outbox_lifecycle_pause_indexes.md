# Rolling back the outbox lifecycle and pause indexes

When a rollback removes `20261213032308_outbox_lifecycle_pause_indexes`, the way back in its header restores the earlier predicates of the partial indexes `outbox_project_kind_due` and `outbox_pause_due` and changes no queued row.
It runs before the way back of `20261211095539_outbox_project`, which drops the `outbox.project` column both indexes read, since the store applied it after that migration.
