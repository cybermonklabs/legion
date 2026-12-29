/** PROTOTYPE, not for merge: writes the pinned-conversation prototype's invented ledger data into a
 *  served Dispatch (the preview's harness, or the browser suite's local server) for one login, over
 *  HTTP alone, with the harness's test bearer for the agents and its dev sign-in for the reader.
 *
 *    bun packages/dispatch/e2e/zz-dock-seed-run.ts <base url> <login> [--answer]
 *
 *  A second run finds the data and stops without writing. Times read "just now": the SQL that sets
 *  them back in the test does not reach a served pod.
 *
 *  With --answer it writes the data if it is not there, then runs until it is stopped: about 8
 *  seconds after each new reply from the login in a seeded item's conversation, it posts one
 *  made-up answer as that item's agent (`zz-dock-answer.ts`). */
export {};

const args = process.argv.slice(2);
const answer = args.includes("--answer");
const [base, login] = args.filter((arg) => arg !== "--answer");
if (base === undefined || login === undefined || !/^https?:\/\//.test(base)) {
  console.error(
    "usage: bun packages/dispatch/e2e/zz-dock-seed-run.ts <base url> <login> [--answer]"
  );
  process.exit(2);
}
process.env.PLAYWRIGHT_BASE_URL = base.replace(/\/+$/, "");
// Without its own token the suite's client sends the harness's test bearer.
delete process.env.E2E_AGENT_TOKEN;
// Dynamic: the client reads PLAYWRIGHT_BASE_URL when it loads.
const { DOCK_PROJECT, dockWritten, writeDock } = await import("./zz-dock-data");

/** Whether the data is there, asked again while Dispatch cannot be reached in answer mode. */
async function written(): Promise<boolean> {
  for (;;) {
    try {
      return await dockWritten();
    } catch (error) {
      if (!answer) throw error;
      console.log(
        `cannot reach Dispatch at ${base} (${error instanceof Error ? error.message.split("\n")[0] : String(error)}); trying again in 2 s`
      );
      await Bun.sleep(2000);
    }
  }
}

if (await written()) {
  console.log(`The ${DOCK_PROJECT} data is there already at ${base}; nothing written.`);
} else {
  const { keys, seeded } = await writeDock(login);
  console.log(JSON.stringify({ base, issues: keys, login, ...seeded }));
}
if (answer) {
  // Dynamic for the same reason: it loads the client, which reads PLAYWRIGHT_BASE_URL.
  const { answerForever } = await import("./zz-dock-answer");
  await answerForever(login);
}
