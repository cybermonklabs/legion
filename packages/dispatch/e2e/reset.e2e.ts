/** The row stays on the real stack: `resetDatabase()` empties a database the harness's real
 *  Dispatch migrated, asks that server to close its documents first, and runs under the psql
 *  session a worker holds, and the abandoned reset it stands up is a backend of that database.
 *  A stub has none of these. */
import { once } from "node:events";

import { harnessApplicationName, spawnPsql, sql } from "./psql";
import { resetDatabase, sqlLiteral } from "./seed";
import { expect, test } from "./test";

// The reset a row gave up on (dispatch://INFRA-3149, run 46190736647): at the row's deadline
// Playwright ends the worker and its psql with it, and PostgreSQL goes on running the statement
// that psql sent, the reset's DO block, holding every table it locked. The next row's reset then
// met those locks. This row stands that abandoned reset up and requires the next reset to finish:
//
// - The abandoned reset is a psql under the harness's name (`harnessApplicationName`) that holds
//   ACCESS EXCLUSIVE on agent_read_tokens, the first table the reset locks, inside a statement that
//   does not end on its own: it waits for an advisory lock a second psql holds.
// - That psql is ended with SIGTERM, as the worker's exit ends the harness's own psql, and its
//   backend is read still running its statement, holding the table: PostgreSQL does not see the
//   client that left.
// - `resetDatabase()` then has to finish, and the backend has to be gone.
//
// The holder of the advisory lock is a psql under another name, as a server process or a person's
// session is: the reset may not end it, and it holds no table the reset locks, so it is what keeps
// the abandoned statement running and nothing more. Neither psql's statement names a time: the
// abandoned one ends when the reset ends its backend, and the holder when the row closes its
// stdin, which psql reads as the end of its input.
//
// Without the reset's terminate the reset waits for agent_read_tokens for as long as the abandoned
// backend lives, which is to the row's deadline, and its last line on the worker's stderr names the
// table and that backend.
//
// The row drives no browser and is in this suite anyway, on the exemption e2e/no-browser-rows.ts
// gives it: `resetDatabase()` empties a database the harness's real Dispatch migrated and asks
// that server to close its documents first, and no bun test has either.
const key = "hashtext('the abandoned reset of e2e/reset.e2e.ts')";

test("a reset ends the backend of a reset its row gave up on, then empties the database", async () => {
  const holderName = "dispatch-e2e-reset-row-holder";
  const holder = spawnPsql(holderName);
  const abandoned = spawnPsql();
  try {
    holder.stdin.write(`select pg_advisory_lock(${key});\n`);
    await expect
      .poll(
        () =>
          sql(
            `select count(*) from pg_locks l join pg_stat_activity a on a.pid = l.pid
              where l.locktype = 'advisory' and l.granted and a.application_name = ${sqlLiteral(holderName)}`
          ),
        { message: "the holder's psql took its advisory lock" }
      )
      .toBe("1");

    abandoned.stdin.write(
      `begin;\nlock table agent_read_tokens in access exclusive mode;\nselect pg_advisory_lock(${key});\n`
    );
    let pid = "";
    await expect
      .poll(
        async () => {
          pid = await sql(
            `select a.pid from pg_locks l join pg_stat_activity a on a.pid = l.pid
              where l.relation = 'agent_read_tokens'::regclass and l.mode = 'AccessExclusiveLock'
                and l.granted and a.application_name = ${sqlLiteral(harnessApplicationName)}
                and a.wait_event_type = 'Lock' and a.wait_event = 'advisory'`
          );
          return pid;
        },
        {
          message:
            "the abandoned reset holds agent_read_tokens inside a statement still running, waiting for the advisory lock",
        }
      )
      .not.toBe("");

    const ended = once(abandoned, "exit");
    abandoned.kill("SIGTERM");
    await ended;
    expect(
      await sql(`select state from pg_stat_activity where pid = ${pid}`),
      `the backend ${pid} goes on with its statement once its psql is gone, as an abandoned reset's does`
    ).toBe("active");

    await resetDatabase();

    await expect
      .poll(() => sql(`select count(*) from pg_stat_activity where pid = ${pid}`), {
        message: `the reset ended the abandoned backend ${pid}`,
      })
      .toBe("0");
    expect(
      await sql("select string_agg(email, ',' order by email) from people"),
      "the reset emptied the database and wrote back the people the scenarios act as"
    ).toBe("alice,bob");
  } finally {
    abandoned.kill("SIGTERM");
    const closed = once(holder, "exit");
    holder.stdin.end();
    await closed;
  }
});
