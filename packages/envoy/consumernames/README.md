# consumernames

`github.com/sjawhar/envoy/consumernames` holds the names of the durable consumers that Dispatch and the Legion daemon keep on the notification stream `ENVOY_NOTIFICATIONS`.
Each of these names is fixed: it stays the same over every restart.
The package also holds the prefixes of the names that older listeners gave their sessions' consumers.

| Whose | Names |
| --- | --- |
| Dispatch | `delivery-events`, `delivery-jobs` |
| A project's daemon | `legion-go-<project>-<kind>`, `legion-go-<token>-answers` |
| Older listeners, for their sessions | `s-<session id>`, `session~<random>` |

Only an older Dispatch build creates `delivery-jobs`.
The name stays, because that build needs it during a roll and after a rollback, and Dispatch's delivery reconcile deletes the consumer by it.

No program makes a consumer for a session any more.
`envoy-infra buckets retire` deletes those that an older listener left.
