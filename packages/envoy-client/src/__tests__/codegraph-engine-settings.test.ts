import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { codegraphEngineSettings } from "../dispatch-codegraph-release";

const ENGINE_SETTINGS_GO = new URL(
  "../../../envoy/internal/codegraphbases/engine_settings.go",
  import.meta.url
);

/**
 * The names that Go's EngineSettings() returns, read from engine_settings.go. Each element of its
 * []string literal is a string literal or a string constant that the file declares; anything
 * else, or no such function, throws, so a source this cannot read never passes as an empty list.
 */
function goEngineSettings(source: string): string[] {
  const body = /\nfunc EngineSettings\(\) \[\]string \{\n\treturn \[\]string\{([^}]*)\}\n\}\n/.exec(
    source
  )?.[1];
  if (body === undefined) {
    throw new Error("engine_settings.go has no EngineSettings() that returns one []string literal");
  }
  const constants = new Map(
    Array.from(
      source.matchAll(/^\t([A-Za-z_][A-Za-z0-9_]*)\s*=\s*"([^"\\]*)"$/gm),
      ([, name, value]) => [name, value]
    )
  );
  const elements = body
    .split(",")
    .map((element) => element.trim())
    .filter((element) => element !== "");
  return elements.map((element) => {
    const value = /^"([^"\\]*)"$/.exec(element)?.[1] ?? constants.get(element);
    if (value === undefined) {
      throw new Error(
        `EngineSettings() returns ${element}, which engine_settings.go does not declare as a string`
      );
    }
    return value;
  });
}

test("the local engine-id run accepts the settings of Go's EngineSettings(), in its order", () => {
  const go = goEngineSettings(readFileSync(ENGINE_SETTINGS_GO, "utf8"));
  expect(go.length).toBeGreaterThan(0);
  expect<string[]>([...codegraphEngineSettings]).toEqual(go);
});
