import { describe, expect, test } from "bun:test";

import { stubProjectNames } from "../configurations";
import { stubSelection } from "../stub/selection";

function selectionOf(argv: readonly string[], env: NodeJS.ProcessEnv = {}, processes = 1) {
  return stubSelection({ argv, env, processes, projects: stubProjectNames });
}

describe("which runs hold a stubbed row", () => {
  test("a run that names a stub project does, and one that names only others does not", () => {
    expect(selectionOf(["--project=stub"]).holdsStubRow).toBe(true);
    expect(selectionOf(["--project", "stub-phone"]).holdsStubRow).toBe(true);
    expect(selectionOf(["--project=chromium", "--project=stub"]).holdsStubRow).toBe(true);
    expect(selectionOf(["--project=stub-layout"]).holdsStubRow).toBe(true);
    expect(selectionOf(["--project=visual", "--project=visual-phone"]).holdsStubRow).toBe(false);
    expect(selectionOf(["--no-deps", "--project=webkit-alone"]).holdsStubRow).toBe(false);
  });

  test("a deployed run and two-process mode hold none", () => {
    expect(selectionOf([], { PLAYWRIGHT_BASE_URL: "https://dispatch.example" }).holdsStubRow).toBe(
      false
    );
    expect(selectionOf([], {}, 2).holdsStubRow).toBe(false);
  });
});

describe("which runs are the stubbed layer alone", () => {
  test("a run of the stub projects and nothing else, which starts no stack", () => {
    expect(selectionOf(["--project=stub", "--project=stub-phone"]).onlyStub).toBe(true);
    expect(
      selectionOf(["--project=stub", "--project=stub-phone", "--project=stub-layout"]).onlyStub
    ).toBe(true);
    expect(selectionOf(["--project=stub", "--project=chromium"]).onlyStub).toBe(false);
    expect(selectionOf([]).onlyStub).toBe(false);
  });
});

describe("how `--project` is read, which is what the stub-only answer rests on", () => {
  test("one flag takes every value, as Playwright's variadic option does", () => {
    const both = selectionOf(["--project", "stub", "chromium"]);
    expect(both.holdsStubRow).toBe(true);
    expect(both.onlyStub).toBe(false);
    expect(selectionOf(["--project", "stub", "--grep", "@phone"]).onlyStub).toBe(true);
  });

  test("a name is matched without regard to case, as Playwright matches it", () => {
    expect(selectionOf(["--project=STUB"]).onlyStub).toBe(true);
    expect(selectionOf(["--project", "Stub-Phone"]).holdsStubRow).toBe(true);
  });

  test("a `*` pattern keeps everything, because this cannot say which projects it names", () => {
    const everything = selectionOf(["--project", "*"]);
    expect(everything.holdsStubRow).toBe(true);
    expect(everything.onlyStub).toBe(false);
    expect(selectionOf(["--project=stub*"]).onlyStub).toBe(false);
  });
});
