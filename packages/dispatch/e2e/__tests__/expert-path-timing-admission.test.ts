import { expect, test } from "bun:test";
import { join } from "node:path";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { ROUTES, stamp } from "../../scripts/expert-path/expert-path-inputs";
import { checkRecord } from "../../scripts/expert-path/expert-path-record";
import { UNATTRIBUTED_BUILD } from "../../scripts/expert-path/expert-path-schema";
import { rowLimit } from "./bounded-subprocess";
import {
  count,
  deploymentExamples,
  postRollFixture,
  twoDeployments,
} from "./expert-path-timing-deployment-fixtures";
import {
  build,
  cli,
  deliveryLogs,
  deliveryParts,
  deliveryRow,
  firstBuild,
  login,
  otherBuild,
  pods,
  required,
  secondBuild,
  servers,
  window,
} from "./expert-path-timing-fixtures";

const dirs = temporaryDirectories("expert-path-timing-admission");
const stubDirs = temporaryDirectories("expert-path-timing-admission-stubs", {
  root: bunModuleRoot(),
});

const stranger = "dispatch-77f9c8d7b-stranger";
const foreign = "c".repeat(40);
const asks = `Server GET ${ROUTES.ask}`;
// Every list of All people counts below follows this order of the rows' Browser asset cells.
const labels = [`${build}, ${otherBuild}`, firstBuild, secondBuild, UNATTRIBUTED_BUILD];
const full = ["40", "20", "20", "0"];

// Press 1 uses the first deployment's asset and press 40 the second's. A RUM mark and its request
// line come from two clocks, so press 40's line can be written just after its draw.
const sides = [
  {
    name: "before the window",
    edge: "first",
    id: "inbox-open-1",
    markAt: window.from + 9,
    insideAt: window.from,
    outsideAt: window.from - 1,
    otherServer: servers[1],
    toOtherServer: ["40", "19", "21", "0"],
    oneFewer: ["39", "19", "20", "0"],
  },
  {
    name: "after the window end",
    edge: "last",
    id: "inbox-open-40",
    markAt: window.to - 1,
    insideAt: window.to - 1,
    outsideAt: window.to,
    otherServer: servers[0],
    toOtherServer: ["40", "21", "19", "0"],
    oneFewer: ["39", "20", "19", "0"],
  },
];

function moved(id: string, markAt: number, lineAt: number) {
  return deploymentExamples().map((example) => {
    if (example.mark.id !== id) return example;
    const { mark, request } = example;
    return {
      ...example,
      pod: stranger,
      mark: { ...mark, attributes: { ...mark.attributes, timestamp: stamp(markAt) } },
      request: { ...request, timestamp: stamp(lineAt) },
    };
  });
}

async function read(
  podBuilds: Record<string, string>,
  examples = deploymentExamples(),
  lines: readonly unknown[] = []
) {
  const directory = dirs();
  const { flags, env, preload, logFile } = await postRollFixture(
    directory,
    stubDirs(),
    servers,
    examples
  );
  const deployments = join(directory, "deployments.json");
  const log = [await Bun.file(logFile).text(), ...lines.map((line) => JSON.stringify(line))];
  const given = { ...twoDeployments, podBuilds: { ...twoDeployments.podBuilds, ...podBuilds } };
  await Promise.all([
    Bun.write(logFile, log.join("\n")),
    Bun.write(deployments, JSON.stringify(given)),
  ]);
  return cli([...flags, "--deployments", deployments], env, preload);
}

function inboxOpen(markdown: string, part: string): readonly string[] {
  return labels.map((label) => count(markdown, "Inbox open row", part, label));
}

function delivery(markdown: string, part: (typeof deliveryParts)[number]) {
  return {
    configured: required(deliveryRow(markdown, part, "Configured login").split("|")[6]).trim(),
    all: labels.map((label) => count(markdown, "Message delivery", part, label)),
  };
}

function noteFigure(markdown: string, prefix: string, figure: RegExp): string {
  const line = required(markdown.split("\n").find((text) => text.startsWith(prefix)));
  return required(figure.exec(line)?.[1]);
}

function pressCoverage(markdown: string) {
  const prefix = "- All people Inbox open row, full selected window:";
  return {
    marks: noteFigure(markdown, prefix, /(\d+) named marks/),
    observed: noteFigure(markdown, prefix, /(\d+) with an observed draw/),
    excluded: noteFigure(markdown, prefix, /(\d+) excluded/),
    withoutServer: noteFigure(markdown, prefix, /with no server part: (\d+)/),
  };
}

function deliveryPairs(markdown: string): string {
  return noteFigure(markdown, "- All people delivery logs:", /(\d+) matched Send/);
}

// Keeps the stamp's sub-millisecond digits, which the delivery parts are timed from.
function shifted(text: string, ms: number): string {
  return stamp(Date.parse(`${text.slice(0, 23)}Z`) + ms).replace(/Z$/, text.slice(23));
}

for (const side of sides) {
  test(
    `CLI refuses in-window requests from unmapped pods or unselected builds (${side.edge} millisecond)`,
    async () => {
      const examples = moved(side.id, side.markAt, side.insideAt);
      const [mapped, unmapped, foreignBuild] = await Promise.all([
        read({ [stranger]: side.otherServer }, examples),
        read({}, examples),
        read({ [stranger]: foreign }, examples),
      ]);
      expect(mapped.stderr).toBe("");
      expect(mapped.status).toBe(0);
      expect(inboxOpen(mapped.stdout, "Whole step")).toEqual(full);
      expect(inboxOpen(mapped.stdout, asks)).toEqual(side.toOtherServer);
      checkRecord(mapped.stdout);
      for (const run of [unmapped, foreignBuild]) {
        expect(run.status).toBe(2);
        expect(run.stdout).toBe("");
        expect(run.stderr).toContain(stranger);
        expect(run.stderr).toContain(stamp(side.insideAt));
      }
      expect(foreignBuild.stderr).toContain(foreign);
    },
    rowLimit({ atOnce: ["short", "short", "short"] })
  );

  test(
    `CLI join-margin retention distinguishes unmapped pods from unselected builds (${side.name})`,
    async () => {
      const examples = moved(side.id, side.markAt, side.outsideAt);
      const [mapped, unmapped, foreignBuild] = await Promise.all([
        read({ [stranger]: side.otherServer }, examples),
        read({}, examples),
        read({ [stranger]: foreign }, examples),
      ]);
      for (const run of [mapped, unmapped, foreignBuild]) {
        expect(run.stderr).toBe("");
        expect(run.status).toBe(0);
        checkRecord(run.stdout);
      }
      expect(inboxOpen(mapped.stdout, "Whole step")).toEqual(full);
      expect(inboxOpen(mapped.stdout, "Browser request")).toEqual(full);
      expect(inboxOpen(mapped.stdout, asks)).toEqual(side.toOtherServer);
      expect(pressCoverage(mapped.stdout)).toEqual({
        marks: "40",
        observed: "40",
        excluded: "0",
        withoutServer: "0",
      });
      expect(inboxOpen(unmapped.stdout, "Whole step")).toEqual(full);
      expect(inboxOpen(unmapped.stdout, "Browser request")).toEqual(full);
      expect(inboxOpen(unmapped.stdout, asks)).toEqual(side.oneFewer);
      expect(pressCoverage(unmapped.stdout)).toEqual({
        marks: "40",
        observed: "40",
        excluded: "0",
        withoutServer: "1",
      });
      expect(inboxOpen(foreignBuild.stdout, "Whole step")).toEqual(side.oneFewer);
      expect(inboxOpen(foreignBuild.stdout, "Browser request")).toEqual(side.oneFewer);
      expect(inboxOpen(foreignBuild.stdout, asks)).toEqual(side.oneFewer);
      expect(pressCoverage(foreignBuild.stdout)).toEqual({
        marks: "40",
        observed: "39",
        excluded: "1",
        withoutServer: "0",
      });
    },
    rowLimit({ atOnce: ["short", "short", "short"] })
  );
}

test(
  "CLI pairs a Send with a post-window accept only from an admitted pod",
  async () => {
    const n = 100;
    const [send, accept] = deliveryLogs(n, { send: { caller: login } });
    const shift = window.to - 200 - (window.from + 5000 * n);
    const sendLine = {
      ...send,
      timestamp: shifted(send.timestamp, shift),
      resource: { labels: { pod_name: pods[0] } },
    };
    const acceptLine = {
      ...accept,
      timestamp: shifted(accept.timestamp, shift),
      jsonPayload: {
        ...accept.jsonPayload,
        envoy_stored_at: shifted(accept.jsonPayload.envoy_stored_at, shift),
      },
      resource: { labels: { pod_name: stranger } },
    };
    expect(Date.parse(sendLine.timestamp)).toBeLessThan(window.to);
    expect(Date.parse(acceptLine.timestamp)).toBeGreaterThanOrEqual(window.to);
    const examples = deploymentExamples();
    const lines = [sendLine, acceptLine];
    const [admitted, unmapped, foreignBuild] = await Promise.all([
      read({ [stranger]: servers[1] }, examples, lines),
      read({}, examples, lines),
      read({ [stranger]: foreign }, examples, lines),
    ]);
    for (const run of [admitted, unmapped, foreignBuild]) {
      expect(run.stderr).toBe("");
      expect(run.status).toBe(0);
      checkRecord(run.stdout);
    }
    expect(deliveryPairs(admitted.stdout)).toBe("1");
    expect(deliveryPairs(unmapped.stdout)).toBe("0");
    expect(deliveryPairs(foreignBuild.stdout)).toBe("0");
    const paired = { configured: "1", all: ["1", "1", "0", "0"] };
    const none = { configured: "0", all: ["0", "0", "0", "0"] };
    // The fifth part times a listener line, which these runs leave out.
    for (const part of deliveryParts.slice(0, 4)) {
      expect(delivery(admitted.stdout, part)).toEqual(paired);
      expect(delivery(unmapped.stdout, part)).toEqual(none);
      expect(delivery(foreignBuild.stdout, part)).toEqual(none);
    }
  },
  rowLimit({ atOnce: ["short", "short", "short"] })
);
