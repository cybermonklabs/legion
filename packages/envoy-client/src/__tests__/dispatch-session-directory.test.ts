import { describe, expect, test } from "bun:test";
import { existsSync, mkdirSync, readdirSync, readFileSync, statSync } from "node:fs";
import { homedir } from "node:os";
import { join } from "node:path";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { sessionDirectory, sessionStateRoot, writeAtomically } from "../dispatch-session-directory";
import { dispatch } from "./dispatch-in-process";

const root = temporaryDirectories("dispatch-session-directory");

describe("session directory", () => {
  test("DISPATCH_STATE_DIR is the root, else XDG_STATE_HOME's dispatch; empty counts as unset", () => {
    expect(sessionStateRoot({ DISPATCH_STATE_DIR: "/state", XDG_STATE_HOME: "/xdg" })).toBe(
      "/state"
    );
    expect(sessionStateRoot({ DISPATCH_STATE_DIR: "", XDG_STATE_HOME: "/xdg" })).toBe(
      "/xdg/dispatch"
    );
    expect(sessionDirectory({ DISPATCH_STATE_DIR: "/state" }, "s1")).toBe("/state/sessions/s1");
  });

  test("uses the supplied HOME when neither state directory is set", () => {
    expect(sessionStateRoot({ HOME: "/given-home" })).toBe("/given-home/.local/state/dispatch");
    expect(
      sessionStateRoot({ HOME: "/given-home", XDG_STATE_HOME: "", DISPATCH_STATE_DIR: "" })
    ).toBe("/given-home/.local/state/dispatch");
    expect(sessionStateRoot({})).toBe(join(homedir(), ".local", "state", "dispatch"));
    expect(sessionStateRoot({ HOME: "" })).toBe(join(homedir(), ".local", "state", "dispatch"));
  });

  test("the CLI takes its machine and state home from its given environment", async () => {
    const home = root();
    const decoy = root();
    const restore = captureEnvironment(["HOME", "ENVOY_MACHINE_ID", "AGENTBOX_HOST"]);
    let body: unknown;
    const server = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      async fetch(request) {
        body = await request.json();
        return Response.json({ repo: "acme/widgets" });
      },
    });
    try {
      process.env.HOME = decoy;
      process.env.ENVOY_MACHINE_ID = "decoy-machine";
      process.env.AGENTBOX_HOST = "decoy-agentbox";
      const result = await dispatch(
        ["config", "set", "default-repository", "acme/widgets", "--project", "CORE"],
        {
          HOME: home,
          ENVOY_MACHINE_ID: "given-machine",
          DISPATCH_HOST: "omp",
          DISPATCH_SESSION_ID: "given-session",
          DISPATCH_URL: server.url.origin,
          DISPATCH_TOKEN: fixtureSecret("dsp"),
        },
        "",
        home
      );
      expect(result.code, result.stdout + result.stderr).toBe(0);
      expect(body).toEqual({
        repo: "acme/widgets",
        actor: {
          kind: "session",
          id: "given-session",
          origin: { cwd: home, host: "omp", machine: "given-machine" },
        },
      });
      expect(
        existsSync(join(home, ".local/state/dispatch/sessions/given-session/results.jsonl"))
      ).toBe(true);
      expect(existsSync(join(decoy, ".local"))).toBe(false);
    } finally {
      server.stop(true);
      restore();
    }
  });

  test("a session id that could leave the state directory is refused", () => {
    expect(() => sessionDirectory({ DISPATCH_STATE_DIR: root() }, "../x")).toThrow();
    expect(() => sessionDirectory({ DISPATCH_STATE_DIR: root() }, "..")).toThrow();
  });
});

describe("writeAtomically", () => {
  test("replaces the file owner-only and leaves no temporary file", () => {
    const dir = root();
    const file = join(dir, "state.json");
    writeAtomically(file, "old");
    writeAtomically(file, "new");
    expect(readFileSync(file, "utf-8")).toBe("new");
    expect(statSync(file).mode & 0o777).toBe(0o600);
    expect(readdirSync(dir)).toEqual(["state.json"]);
  });

  test("a rename that fails throws and removes its temporary file", () => {
    const dir = root();
    const target = join(dir, "taken");
    mkdirSync(target);
    expect(() => writeAtomically(target, "text")).toThrow();
    expect(readdirSync(dir)).toEqual(["taken"]);
  });
});
