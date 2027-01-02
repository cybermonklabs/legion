import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import {
  MOD_MIN_CLAUDE_VERSION,
  MOD_PLUGIN_NAME,
  RECOVERY_MARKER_PREFIX,
} from "../../../../claude-envoy/hooks/mod-protocol.gen";
import {
  isRecoveryMarker,
  modVersionAtLeast,
  resolveModSocketPath,
} from "../../../../claude-envoy/hooks/mod-runtime";

interface SocketPathVector {
  readonly name: string;
  readonly sessionId: string;
  readonly env: Readonly<Record<string, string>>;
  readonly path?: string;
  readonly passedOver?: readonly string[];
  readonly refusal?: string;
}

const vectors: readonly SocketPathVector[] = JSON.parse(
  readFileSync(join(import.meta.dir, "../../abi/mod/testdata/socket-path.json"), "utf8")
);

test("the mod's socket path rule gives the path or the refusal of each vector the Go rule gives", () => {
  expect(vectors.length).toBeGreaterThan(0);
  for (const vector of vectors) {
    const resolved = resolveModSocketPath(vector.sessionId, vector.env);
    const want =
      vector.refusal === undefined
        ? { path: vector.path, passedOver: vector.passedOver ?? [] }
        : { refusal: vector.refusal };
    expect({ name: vector.name, ...resolved }).toEqual({ name: vector.name, ...want });
  }
});

test("the mod's runtime uses the generated plugin name, recovery prefix and version floor", () => {
  const path = resolveModSocketPath("s1", { XDG_RUNTIME_DIR: "/r" }).path;
  expect(path?.startsWith(`/r/${MOD_PLUGIN_NAME}/`)).toBe(true);
  expect(isRecoveryMarker(`${RECOVERY_MARKER_PREFIX}0a1b2c3d-0000-4000-8000-00000000000f`)).toBe(
    true
  );
  expect(isRecoveryMarker(`${RECOVERY_MARKER_PREFIX}0a1b2c3d-0000-4000-8000-00000000000F`)).toBe(
    false
  );
  expect(isRecoveryMarker(` ${RECOVERY_MARKER_PREFIX}0a1b2c3d-0000-4000-8000-00000000000f`)).toBe(
    false
  );
  expect(modVersionAtLeast(MOD_MIN_CLAUDE_VERSION, MOD_MIN_CLAUDE_VERSION)).toBe(true);
  expect(modVersionAtLeast("2.1.355", MOD_MIN_CLAUDE_VERSION)).toBe(true);
  expect(modVersionAtLeast("2.1.309", MOD_MIN_CLAUDE_VERSION)).toBe(false);
  expect(modVersionAtLeast("2.1.310-beta", "2.1.310")).toBe(true);
  expect(modVersionAtLeast("next", "2.1.310")).toBe(false);
});
