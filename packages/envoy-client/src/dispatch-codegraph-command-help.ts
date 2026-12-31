// The names, sentences and help of `dispatch codegraph-source` and `dispatch codegraph-engine`. It
// imports nothing, so the docs site's reference generator reads it through
// //packages/envoy-client:docs_reference_inputs without the client that runs the commands.

export const CODEGRAPH_SOURCE_COMMAND = "codegraph-source";
export const CODEGRAPH_ENGINE_COMMAND = "codegraph-engine";

export type CodegraphCommand = typeof CODEGRAPH_SOURCE_COMMAND | typeof CODEGRAPH_ENGINE_COMMAND;

export const CODEGRAPH_SOURCE_SENTENCE =
  "Manage the repositories that receive shared CodeGraph bases.";
export const CODEGRAPH_ENGINE_SENTENCE = "Manage the engines that build shared CodeGraph bases.";

const holdSelection = (repository: boolean) =>
  `--test --hash SHA256${repository ? " --repository-id ID" : ""}`;
const engineChange = (action: string) => `${action} --hash SHA256 [--test]`;

// The verbs of each command, in the order the help lists them, each with its usage.
export const CODEGRAPH_USAGES = {
  "codegraph-source": {
    add: "add REPO [--branch BRANCH] [--test] [--authorization-only --repository-id ID]",
    remove: "remove REPO [--test]",
    list: "list [--test]",
    withdraw: "withdraw --generation UUID [--test]",
    "fault-status": `fault-status ${holdSelection(true)}`,
    "fault-clear": `fault-clear ${holdSelection(true)}`,
    fault:
      "fault --repo REPO --kind KIND [--bucket REGION] [--seconds N] [--every-attempt]\n      dispatch codegraph-source fault --test --kind hold-replacement --repository-id ID --hash SHA256 --seconds N",
    probe: "probe --test --repo REPO --worker WORKER",
  },
  "codegraph-engine": {
    fault: "fault --test --kind hold-retirement --hash SHA256 --seconds N --disposable",
    "fault-status": `fault-status ${holdSelection(false)}`,
    "fault-clear": `fault-clear ${holdSelection(false)}`,
    add: "add --release TAG [--setting NAME=VALUE ...] [--test]",
    activate: engineChange("activate"),
    retry: engineChange("retry"),
    retire: engineChange("retire"),
    list: "list [--test]",
  },
} as const satisfies Record<CodegraphCommand, Readonly<Record<string, string>>>;

export function codegraphHelp(command: CodegraphCommand): string {
  return [
    ...Object.values(CODEGRAPH_USAGES[command]).map(
      (usage, index) => `${index === 0 ? "Usage:" : "      "} dispatch ${command} ${usage}`
    ),
    "",
    command === CODEGRAPH_SOURCE_COMMAND ? CODEGRAPH_SOURCE_SENTENCE : CODEGRAPH_ENGINE_SENTENCE,
    "",
    "Use --test to select the test scope. Faults always apply to the test scope.",
    "For a write, --request-key KEY reuses the Idempotency-Key from an earlier attempt.",
    "Use Dispatch credentials for an administrator scoped to the configured CodeGraph owner project.",
  ].join("\n");
}
