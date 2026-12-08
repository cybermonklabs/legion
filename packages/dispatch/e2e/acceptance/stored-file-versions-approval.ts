// stored-file-versions-approval.ts NAME=ARTIFACT_ID@VERSION...: reads each named document version
// as the approval eval's recipes read the documents of a case, through `replayCase` of this
// checkout's scripts/approval-eval/replay.ts, which reads each version through `readVersion` and
// `readJson`, against the Dispatch that DISPATCH_URL and DISPATCH_TOKEN_FILE name. It prints one
// JSON line per document, {name, complete, markdown, refusal}, or {name, error} for a read that
// threw, and exits 2 on an argument it cannot read. stored-file-versions.sh beside it runs it.
import { join } from "node:path";

// Loaded by their paths because a static import cannot work here: replay.ts and dispatch-read.ts
// are scripts/approval-eval's, outside the composite e2e program that typechecks this file, and
// tsc refuses such a program a file it does not list (TS6307), as e2e/tsconfig.json says of its
// JSON fixtures.
const replayPath = join(import.meta.dir, "../../../../scripts/approval-eval/replay.ts");
const readPath = join(import.meta.dir, "../../../../scripts/approval-eval/dispatch-read.ts");
const { replayCase } = await import(replayPath);
const { dispatchConfig } = await import(readPath);

// The Dispatch config, read once, on the first case: a read that fails fails every case alike.
let config: Promise<unknown> | undefined;
for (const argument of Bun.argv.slice(2)) {
  const parsed = /^([^=]+)=([^@]+)@([1-9][0-9]*)$/.exec(argument);
  if (parsed === null) {
    console.error(
      `usage: bun stored-file-versions-approval.ts NAME=ARTIFACT_ID@VERSION...: ${argument}`
    );
    process.exit(2);
  }
  const [, name, artifactId, number] = parsed;
  const version = Number(number);
  // A case row as replayCase reads it: an approval block of one document, asked about at that
  // version.
  const row = {
    caseId: name,
    approval: {
      documents: [
        {
          name: `${name}.md`,
          artifactId,
          version,
          requestedVersion: version,
        },
      ],
    },
  };
  try {
    config ??= dispatchConfig();
    const replayed = await replayCase(row, await config);
    const [document] = replayed.documents;
    console.log(
      JSON.stringify({
        name,
        complete: replayed.complete,
        markdown: document.markdown,
        refusal: document.refusal,
      })
    );
  } catch (error) {
    console.log(JSON.stringify({ name, error: String(error) }));
  }
}
