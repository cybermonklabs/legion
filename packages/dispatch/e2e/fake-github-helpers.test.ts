import { afterEach, describe, expect, test } from "bun:test";

import { recordRepositoryIds } from "./fake-github-helpers";
import { noFakeGithubPort } from "./harness-ports";

const held = { ...process.env };

afterEach(() => {
  process.env = { ...held };
});

describe("recordRepositoryIds", () => {
  test(`writes nothing when FAKE_GITHUB_PORT is ${noFakeGithubPort}, the port of a run with no fake GitHub`, async () => {
    process.env.FAKE_GITHUB_PORT = String(noFakeGithubPort);
    delete process.env.PLAYWRIGHT_BASE_URL;
    delete process.env.DISPATCH_E2E_STACKS;
    expect(await recordRepositoryIds(["cybermonklabs/legion"])).toBeUndefined();
  });

  test("names the fake GitHub and the way out when the port it is given answers nothing", async () => {
    process.env.FAKE_GITHUB_PORT = "2";
    delete process.env.PLAYWRIGHT_BASE_URL;
    delete process.env.DISPATCH_E2E_STACKS;
    const failure = await recordRepositoryIds(["cybermonklabs/legion"]).catch(
      (error: Error) => error
    );
    expect(failure).toBeInstanceOf(Error);
    expect((failure as Error).message).toBe(
      "the repository ids of cybermonklabs/legion come from the fake GitHub (e2e/fake-github.ts), and nothing answers on 127.0.0.1:2. A run with no fake GitHub sets FAKE_GITHUB_PORT=1."
    );
  });
});
