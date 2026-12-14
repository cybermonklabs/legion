/** Job: no browser row reads real use, so these rows run the expert-path timing CLI and hand its
 *  report planted marks and hold its window: seven completed days by default, its refusal of
 *  eight days, an end off midnight or one past deployment coverage, and Draw estimates that never
 *  grow a completed window. */

import { expect, test } from "bun:test";
import { join } from "node:path";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { DAY, projectMark, ROUTES, stamp } from "../../scripts/expert-path/expert-path-inputs";
import { checkRecord } from "../../scripts/expert-path/expert-path-record";
import { PRESS_LIMIT_MS } from "../../web/src/lib/timing-contract";
import { postRollFixture, twoDeployments } from "./expert-path-timing-deployment-fixtures";
import {
  allSteps,
  build,
  cli,
  figures,
  login,
  markEnvelope,
  pods,
  pressExamples,
  required,
  scope,
  servers,
  timingRow,
  window,
} from "./expert-path-timing-fixtures";
import { makeReport } from "./expert-path-timing-report-fixture";

const dirs = temporaryDirectories("expert-path-timing-window");
const stubDirs = temporaryDirectories("expert-path-timing-window-stubs", { root: bunModuleRoot() });

function horizonExamples() {
  return Array.from({ length: 65 }, (_, i) => i + 1)
    .filter((n) => n !== 20)
    .map((n) => {
      const example = required(pressExamples(n).find(({ step }) => step === "inbox-open"));
      const shift = n >= 11 && n <= 19 ? 6 * DAY : 0;
      const estimated = n > 40;
      const user = estimated ? login : example.request.jsonPayload.caller;
      return {
        ...example,
        pod: pods[0],
        mark: {
          ...example.mark,
          attributes: {
            ...example.mark.attributes,
            timestamp: stamp(Date.parse(example.mark.attributes.timestamp) + shift),
            attributes: {
              ...example.mark.attributes.attributes,
              usr: { id: user },
              context: {
                ...example.mark.attributes.attributes.context,
                render_source: estimated ? "frame_bound" : "element",
              },
            },
          },
        },
        request: {
          ...example.request,
          timestamp: stamp(Date.parse(example.request.timestamp) + shift),
          jsonPayload: { ...example.request.jsonPayload, caller: user },
        },
      };
    });
}

test("CLI defaults to seven completed days and keeps a configured cohort of 19 count-only despite abundant Draw estimates", async () => {
  const directory = dirs();
  const { flags, env, preload } = await postRollFixture(
    directory,
    stubDirs(),
    servers,
    horizonExamples()
  );
  const deployments = join(directory, "deployments.json");
  const [first] = twoDeployments.deployments;
  await Bun.write(
    deployments,
    JSON.stringify({
      deployments: [{ ...first, since: stamp(window.from), until: stamp(window.from + 10 * DAY) }],
      podBuilds: { [pods[0]]: servers[0] },
    })
  );
  const to = flags.indexOf("--to");
  const args = [...flags.slice(0, to), ...flags.slice(to + 2)];
  const run = await cli([...args, "--deployments", deployments], env, preload);
  expect(run.status).toBe(0);
  expect(run.stderr).toBe("");
  const span = `${stamp(window.from)} to ${stamp(window.from + 7 * DAY)}`;
  const configured = timingRow(run.stdout, "Inbox open row", "Whole step", "Configured login");
  expect(configured).toContain(`| ${build} | ${span} | 19 | — | — | — |`);
  expect(timingRow(run.stdout, "Inbox open row", "Whole step", "All people")).toContain(
    `| ${span} | 39 | 41 | 57 | 60 |`
  );
  expect(timingRow(run.stdout, "Inbox open row", "Draw estimate", "Configured login")).toContain(
    `| ${span} | 25 | 73 | 83 | 85 |`
  );
  expect(
    timingRow(run.stdout, "Inbox open row", `Server GET ${ROUTES.ask}`, "All people")
  ).toContain(`| ${span} | 64 |`);
  checkRecord(run.stdout);
});

test("CLI rejects eight days, an off-midnight end and an end past deployment coverage", async () => {
  const directory = dirs();
  const { flags, env, preload } = await postRollFixture(directory, stubDirs(), servers, []);
  const to = flags.indexOf("--to");
  const args = [...flags.slice(0, to), ...flags.slice(to + 2)];
  const [first] = twoDeployments.deployments;
  for (const [name, end, coveredUntil] of [
    ["eight-days", window.from + 8 * DAY, window.from + 10 * DAY],
    ["off-midnight", window.to + 1, window.from + 10 * DAY],
    ["past-coverage", window.from + 4 * DAY, window.from + 3.5 * DAY],
  ] as const) {
    const deployments = join(directory, `${name}.json`);
    await Bun.write(
      deployments,
      JSON.stringify({
        deployments: [{ ...first, since: stamp(window.from), until: stamp(coveredUntil) }],
      })
    );
    expect(
      await cli([...args, "--deployments", deployments, "--to", stamp(end)], env, preload)
    ).toEqual({
      status: 2,
      stdout: "",
      stderr: "Select one to seven completed UTC days within the deployments' joined span.\n",
    });
  }
});

test("Draw estimates never grow a completed Whole step window, while a run at the bound counts toward its threshold", () => {
  const input = allSteps();
  const bound = required(input.marks.find(({ id }) => id === "inbox-first-20"));
  const estimates = Array.from({ length: 10 }, (_, i) =>
    required(
      projectMark(
        markEnvelope(
          `estimate-${i}`,
          window.from + (i < 5 ? 0 : 5 * DAY) + 1000 + i,
          "dispatch.inbox.open",
          "/",
          login,
          { duration_ms: 10, press_to_mark_ms: 10, render_source: "frame_bound" }
        ),
        scope
      )
    )
  );
  const marks = input.marks.map((mark) =>
    mark === bound
      ? required(
          projectMark(
            markEnvelope(mark.id, mark.at + 2 * DAY, mark.name, mark.view, mark.login, {
              over_bound_ms: PRESS_LIMIT_MS,
            }),
            scope
          )
        )
      : mark
  );
  const { rows } = makeReport({
    ...input,
    marks: [...marks, ...estimates],
    window: { from: window.from, to: window.from + 7 * DAY },
  });
  for (const row of rows.filter(({ step }) => step === "inbox-open")) {
    expect(row.window).toEqual(window);
  }
  expect(figures(rows, "inbox-open", "configured", "Draw estimate").count).toBe(5);
  expect(figures(rows, "inbox-open", "configured").count).toBe(20);
  for (const row of rows.filter(({ step }) => step === "inbox-first")) {
    expect(row.window).toEqual({ from: window.from, to: window.from + 3 * DAY });
  }
  expect(figures(rows, "inbox-first", "configured").count).toBe(20);
});
