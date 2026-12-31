import { fstatSync, readSync, writeFileSync } from "node:fs";
import type { IssueDetails } from "@legion/contracts";
import { dispatchCommandUserAgent, runDispatchCli } from "../src/dispatch-cli";
import { readFileText } from "../src/dispatch-file-text";
import { exitProcess } from "../src/process-exit";

const stagingObservation = "--staging-observe-issue-update-v1";
const argv = Bun.argv.slice(2);
const observe = argv[0] === stagingObservation;
if (observe) {
  argv.shift();
  if (argv.length === 0) {
    process.stdout.write(`${stagingObservation}\n`);
    await exitProcess(0);
  }
  const [command, issueFlag, key, fenceFlag, fence, statusFlag, status, ...labels] = argv;
  const permitted =
    command === "issue-update" &&
    issueFlag === "--issue" &&
    key !== undefined &&
    /^[A-Z][A-Z0-9]{0,9}-[1-9]\d*$/.test(key) &&
    fenceFlag === "--expected-sequence" &&
    fence !== undefined &&
    /^[1-9]\d*$/.test(fence) &&
    statusFlag === "--status" &&
    ((status === "todo" &&
      labels.length === 2 &&
      labels[0] === "--labels-add" &&
      labels[1] === "legion") ||
      (status === "backlog" && labels.length === 0));
  let privateChannel = false;
  try {
    privateChannel = fstatSync(3).isSocket();
  } catch {}
  if (!permitted || !privateChannel) {
    process.stderr.write(
      "dispatch: staging issue observation needs a fenced update and a private channel\n"
    );
    await exitProcess(2);
  }
}

let observed = false;
function sendObservation(issue: IssueDetails | null): void {
  observed = true;
  const snapshot =
    issue === null
      ? null
      : {
          key: issue.key,
          project: issue.project,
          repo: issue.repo,
          title: issue.title,
          status: issue.status,
          last_seq: issue.last_seq,
        };
  writeFileSync(3, `${JSON.stringify(snapshot)}\n`);
  const reply = Buffer.alloc(1);
  if (readSync(3, reply) !== 1 || reply[0] !== 49) {
    throw new Error("staging runner did not store the Dispatch issue observation");
  }
}

const code = await runDispatchCli(argv, process.env, {
  stdout: (text) => {
    process.stdout.write(text);
  },
  stdoutBytes: (bytes) => {
    process.stdout.write(bytes);
  },
  stderr: (text) => {
    process.stderr.write(text);
  },
  readText: readFileText,
  cwd: process.cwd(),
  userAgent: dispatchCommandUserAgent(import.meta.url),
  ...(observe ? { observeIssueUpdateBefore: sendObservation } : {}),
});
if (observe && !observed && code !== 0) sendObservation(null);
await exitProcess(code);
