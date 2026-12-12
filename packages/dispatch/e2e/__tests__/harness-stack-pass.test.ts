import { describe, expect, test } from "bun:test";

import { stackPassSelected, stackPassSigningKey } from "../harness-stack-pass";
import { optionValueClasses } from "../playwright-argv";

const spec = "e2e/issues-list-inherited-rank.e2e.ts";
const other = "e2e/claim.e2e.ts";
const command = (...rest: string[]) => ["node", "playwright/cli.js", "test", ...rest];
const selection = {
  argv: command(),
  env: {},
  projects: ["chromium"],
  processes: 1,
  signIn: "dev",
} as const;
const selected = (...rest: string[]) => stackPassSelected({ ...selection, argv: command(...rest) });

describe("the inherited-rank bridge's owned stack", () => {
  test("a full suite, its file, partial filters, regex alternatives and line filters can reach it", () => {
    for (const argv of [
      [],
      [spec],
      ["inherited-rank"],
      ["claim|inherited-rank"],
      [`${spec}:72:1`],
      [`${spec}:72:`],
      ["/INHERITED-RANK/i"],
      ["--project=chromium", spec],
      ["--project", "chromium", "--headed", spec],
      ["--grep", "--ui", spec],
      [other, spec],
    ]) {
      expect(selected(...argv), argv.join(" ")).toBe(true);
    }
  });

  test("unrelated file-only filters do not receive signing input", () => {
    expect(selected(other)).toBe(false);
    expect(selected("claim", "issues-list-order")).toBe(false);
    expect(selected("--grep", spec, other)).toBe(false);
    expect(selected(`--output=${spec}`, other)).toBe(false);
    expect(selected("/INHERITED-RANK/", other)).toBe(false);
  });

  test("each option class consumes its value instead of making it a file filter", () => {
    for (const option of [...optionValueClasses.required, ...optionValueClasses.optional]) {
      expect(selected(option, spec, other), option).toBe(false);
      expect(selected(option, other), option).toBe(true);
    }
    expect(selected("--project", spec, other, "--headed")).toBe(true);
    expect(selected("--project", "chromium", "--headed", other)).toBe(false);
    expect(selected("--shuffle", "--headed", other)).toBe(false);
  });

  test("Playwright's post-separator filter drop also applies to an option's separator value", () => {
    expect(selected(other, "--", spec)).toBe(false);
    expect(selected("--output", "--", other)).toBe(true);
    expect(selected(spec, other, "--", "unused")).toBe(true);
    expect(selected(other, spec, "--", "unused")).toBe(true);
  });

  test("other callers, deployed or reused servers, other projects and other sign-in modes do not opt in", () => {
    for (const env of [
      { PLAYWRIGHT_BASE_URL: "https://dispatch.example.test" },
      { DISPATCH_E2E_REUSE_SERVERS: "1" },
    ]) {
      expect(stackPassSelected({ ...selection, env })).toBe(false);
    }
    for (const projects of [[], ["stub"], ["iphone"], ["chromium-bus"], ["chromium-alone"]]) {
      expect(stackPassSelected({ ...selection, projects })).toBe(false);
    }
    expect(stackPassSelected({ ...selection, processes: 2 })).toBe(false);
    expect(stackPassSelected({ ...selection, signIn: "oidc" })).toBe(false);
    expect(stackPassSelected({ ...selection, argv: ["bun", "e2e/harness-up.ts"] })).toBe(false);
  });
});

test("the child key matches the dev server's HMAC-SHA256 label and unpadded base64url encoding", async () => {
  const encoder = new TextEncoder();
  for (const shared of ["bridge derivation fixture", "UTF-8 fixture: é", "x".repeat(96)]) {
    const key = await crypto.subtle.importKey(
      "raw",
      encoder.encode(shared),
      { name: "HMAC", hash: "SHA-256" },
      false,
      ["sign"]
    );
    const mac = await crypto.subtle.sign("HMAC", key, encoder.encode("dispatch dev sign-in"));
    const expected = Buffer.from(mac).toString("base64url");
    const derived = stackPassSigningKey(shared);
    // Compare booleans so a failing assertion prints no signing values.
    expect(derived === expected).toBe(true);
    expect(derived !== shared && /^[A-Za-z0-9_-]{43}$/.test(derived)).toBe(true);
  }
});
