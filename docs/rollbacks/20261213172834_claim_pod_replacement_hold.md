# Rolling back replacement preparations

Resolve every pod-replacement preparation before stopping the daemons or downgrading them.
An older daemon does not honor these preparations, even if the columns remain in the database.
The migration's header holds its rollback SQL; this page supplies the steps that must happen while a daemon that understands the preparation still runs.

When a rollback removes `20261213172834_claim_pod_replacement_hold`, first resolve every preparation while a daemon that understands it still runs, as the [replacement-preparation rollback procedure](20261213172834_claim_pod_replacement_hold.md) requires.
An older daemon does not honor the preparation.
If the runtime's actual act cannot be resolved, retain the schema and current daemon and report the unresolved preparation rather than clear it to downgrade.
Only after the read is empty may the daemons stop and the way back drop its three claim fields and constraint, before older ways back.

1. Keep the current daemon and worker image running for every project on the database.
   Read the unresolved preparations through the database connection described in [Reaching the daemon's database by hand](../kubernetes/reaching-the-daemons-database-by-hand.md#reaching-the-daemons-database-by-hand):

   ```sql
   select project, token, pod_replacement_operation,
          pod_replacement_incarnation, pod_replacement_pod_uid
   from claims
   where pod_replacement_operation <> ''
   order by project, token;
   ```

2. Let the current daemon resolve each row from the runtime's actual state.
   If the replacement did not happen, its sweep durably releases the preparation before allowing the task to retire or be sent.
   If the suspension happened, the daemon keeps the preparation until it observes the old process's displacement and durably takes its task back for the resumed session.
   A successful replacement may already have deleted its operation/notice record; the claim's preparation must still resolve.
   A runtime read or write that fails, has an uncertain outcome, or cannot acquire the pod's launch turn does not authorize clearing the row.

3. Repeat the read until it is empty.
   If a preparation cannot be resolved safely, retain the schema and the current daemon and image, and report the unresolved project, claim, operation, incarnation and pod.
   Do not clear it by hand, invent a process end or worker answer, or switch to an older daemon to proceed.

4. Once the read is empty, stop every daemon on the database, then repeat the read before running any rollback SQL.
   If a row appeared before the stop, restart the current daemon and return to step 2.
   Only an empty read permits the migration's way back.
   Follow [The ways back a rollback runs](../kubernetes/the-ways-back-a-rollback-runs.md#the-ways-back-a-rollback-runs), including its reverse application order and the other migrations' prerequisites.
   The way back refuses unresolved preparations and drops only this migration's constraint and three columns, then its version row.
   It changes no pending delivery, completed phase, session or stored run.

5. Only after all required ways back finish may the daemon and worker image move to the target release.
   Rolling forward adds the three fields empty; it does not restore a resolved preparation.
