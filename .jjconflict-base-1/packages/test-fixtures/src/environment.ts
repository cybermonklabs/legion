import { afterAll, afterEach } from "bun:test";

export type EnvironmentRestore = () => void;

export function captureEnvironment(names: readonly string[]): EnvironmentRestore {
  const captured = names.map((name) => [name, process.env[name]] as const);
  return () => {
    for (const [name, value] of captured) {
      if (value === undefined) delete process.env[name];
      else process.env[name] = value;
    }
  };
}

export function restoreEnvironment(names: readonly string[]): void {
  const restore = captureEnvironment(names);
  afterEach(restore);
  afterAll(restore);
}
