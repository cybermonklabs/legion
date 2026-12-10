// The native Go test passes the source root, then NAME=ARTIFACT_ID@VERSION arguments.
// This probe prints replayCase's result or thrown error; Go owns every assertion.
import { join } from "node:path";

const root = Bun.argv[2];
if (!root) throw new Error("approval probe requires the source root");
// The runtime root selects the checkout or its isolated control copy. Static imports would
// bypass that choice and test the unmodified reader in the approval control.
const { replayCase } = await import(join(root, "scripts/approval-eval/replay.ts"));
const { dispatchConfig } = await import(join(root, "scripts/approval-eval/dispatch-read.ts"));
const config = await dispatchConfig();

for (const argument of Bun.argv.slice(3)) {
  const parsed = /^([^=]+)=([^@]+)@([1-9][0-9]*)$/.exec(argument);
  if (parsed === null) throw new Error(`invalid approval probe argument: ${argument}`);
  const [, name, artifactId, number] = parsed;
  const version = Number(number);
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
    const replayed = await replayCase(row, config);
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
