import { expect, test } from "bun:test";
import { readFileSync, realpathSync, rmSync, symlinkSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { CARRY_TIMING_PAGE } from "@legion/proof-editor/testing";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

import {
  type Baseline,
  C04D_COMMIT,
  C04D_E2_MEDIANS,
  E2_GATES,
  type Host,
  PASSES,
  podAndMeasurers,
  run,
} from "../tools/carry-timing";
import {
  C2D_NODE,
  checkouts,
  expectTimed,
  flat,
  lineOf,
  measurer,
  notRun,
  PAGE_IN_CHECKOUT,
  pod,
  runOn,
} from "./carry-timing-fixtures";

const checkout = checkouts(temporaryDirectories("carry-timing-provenance"));

/** What `runOn` answers where it refuses `baseline`'s page for `why`: nothing timed, exit 2. */
function refused({ commit, page }: Omit<Baseline, "measure">, why: string) {
  return notRun(`"${page}" is not the page of ${commit}: ${why}`);
}

test("with the host's readings stubbed, the main block's pod passes every check of the host, and its run takes the file CARRY_TIMING_BASELINE names as c04d7c22's page, checked at C04D_COMMIT in the tool's environment, and takes none where the variable is unset or empty", async () => {
  const checked = checkout();
  const timed = measurer(() => flat(() => 1));
  const pages: string[] = [];
  const measure = (page: string) => {
    pages.push(page);
    return timed.measure;
  };
  const host = (variables: Readonly<Record<string, string>>): Host => ({
    arch: "x64",
    env: { ...checked.env, ...variables },
    machineType: async () => undefined,
    measure,
    readFile: (path) => (path === "/sys/fs/cgroup/cpu.max" ? "800000 100000\n" : undefined),
  });
  const mainRun = async (on: Host) => {
    const made = podAndMeasurers(on);
    const result = await run(made.pod, made.measure);
    return { baseline: made.measure.baseline, ...result, calls: timed.calls.count };
  };
  const job = {
    CARRY_TIMING_CPU_LIMIT: "8000",
    CARRY_TIMING_CPU_REQUEST: "4000",
    CARRY_TIMING_NODE: C2D_NODE,
  };
  const named = host({ ...job, CARRY_TIMING_BASELINE: checked.page });
  const handed = { commit: C04D_COMMIT, env: named.env, page: checked.page };
  expect(await mainRun(named)).toEqual({
    baseline: { ...handed, measure },
    ...refused(handed, `its checkout stands at ${checked.commit}`),
  });
  for (const variables of [job, { ...job, CARRY_TIMING_BASELINE: "" }]) {
    expect(await mainRun(host(variables))).toEqual({
      baseline: undefined,
      ...notRun(
        `the gates on node "${C2D_NODE}" of type c2d-highcpu need c04d7c22's page, and none was given`
      ),
    });
  }
  expect(pages).toEqual([CARRY_TIMING_PAGE, CARRY_TIMING_PAGE, CARRY_TIMING_PAGE]);
});

test("a baseline that names the head's own page, in the head's tree, is refused as c04d7c22's with exit 2 and nothing timed, where the same checkout at the commit expected is timed", async () => {
  const checked = checkout();
  await expectTimed(checked);
  writeFileSync(checked.page, "export const page = 2;\n");
  checked.git("commit", "-qam", "the head");
  const head = checked.git("rev-parse", "HEAD");
  expect(await runOn(checked)).toEqual(refused(checked, `its checkout stands at ${head}`));
});

test("a checkout at another commit is refused, though its page is the same file as at the commit expected", async () => {
  const checked = checkout();
  await expectTimed(checked);
  checked.git("commit", "-q", "--allow-empty", "-m", "another");
  const another = checked.git("rev-parse", "HEAD");
  expect(await runOn(checked)).toEqual(refused(checked, `its checkout stands at ${another}`));
});

test("a checkout that changes a file of packages/proof-editor, the page's sources, is refused", async () => {
  const checked = checkout();
  await expectTimed(checked);
  writeFileSync(
    join(checked.repo, "packages/proof-editor/src/carry.ts"),
    "export const carry = 2;\n"
  );
  expect(await runOn(checked)).toEqual(
    refused(
      checked,
      "its checkout changes packages/proof-editor ( M packages/proof-editor/src/carry.ts)"
    )
  );
});

test("a checkout that marks an entry of packages/proof-editor assume-unchanged or skip-worktree, so that git status reads no edit of it, is refused", async () => {
  for (const [bit, file, tag] of [
    ["--assume-unchanged", "packages/proof-editor/src/carry.ts", "h"],
    ["--skip-worktree", PAGE_IN_CHECKOUT, "S"],
  ] as const) {
    const checked = checkout();
    await expectTimed(checked);
    checked.git("update-index", bit, file);
    writeFileSync(join(checked.repo, file), "export const edited = 2;\n");
    expect(checked.git("status", "--porcelain")).toBe("");
    expect(await runOn(checked)).toEqual(
      refused(
        checked,
        `its checkout hides entries of packages/proof-editor from git status (${tag} ${file})`
      )
    );
  }
});

test("a baseline that names no file is refused with exit 2, where the checkout's page is timed", async () => {
  const checked = checkout();
  await expectTimed(checked);
  const missing = { ...checked, page: join(checked.repo, "packages/proof-editor/tests/none.ts") };
  expect(await runOn(missing)).toEqual(refused(missing, "no file resolves from it (ENOENT)"));
});

test("a file of the checkout other than packages/proof-editor/tests/carry-timing-page.ts is refused, though it holds the same page", async () => {
  const checked = checkout();
  await expectTimed(checked);
  const other = { ...checked, page: join(checked.repo, "tests/carry-timing-page.ts") };
  expect(await runOn(other)).toEqual(
    refused(other, `it is ${realpathSync(other.page)}, not its checkout's ${PAGE_IN_CHECKOUT}`)
  );
});

test("c04d7c22's page is timed from the real path the check resolved: a baseline named through a link that is retargeted to another file after the check, before the first build, still times the file checked, and the line names that file", async () => {
  const checked = checkout();
  const link = join(dirname(checked.repo), "carry-timing-page.ts");
  const elsewhere = join(dirname(checked.repo), "elsewhere.ts");
  symlinkSync(checked.page, link);
  writeFileSync(elsewhere, "export const page = 2;\n");
  const head = measurer(() => flat((name) => E2_GATES[name]));
  const c04d = measurer(() => flat((name) => C04D_E2_MEDIANS[name]));
  const built: string[] = [];
  const { code, stdout } = await run(pod(C2D_NODE), {
    baseline: {
      commit: checked.commit,
      env: checked.env,
      // The run makes its measurer between the check and the first build, so the link moves here.
      measure: (path) => {
        rmSync(link);
        symlinkSync(elsewhere, link);
        return () => {
          built.push(readFileSync(path, "utf8"));
          return c04d.measure();
        };
      },
      page: link,
    },
    head: head.measure,
  });
  expect({ baseline: lineOf(stdout).baseline, built, code }).toEqual({
    baseline: { commit: checked.commit, path: realpathSync(checked.page) },
    built: Array.from({ length: PASSES }, () => readFileSync(checked.page, "utf8")),
    code: 0,
  });
});
