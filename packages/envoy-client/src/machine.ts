import { hostname } from "node:os";

export function machineID(env: Readonly<Record<string, string | undefined>> = process.env): string {
  // biome-ignore lint/complexity/useLiteralKeys: ProcessEnv exposes this key through an index signature.
  return env["ENVOY_MACHINE_ID"] || env["AGENTBOX_HOST"] || hostname();
}

export function machineLabel(): string | undefined {
  // biome-ignore lint/complexity/useLiteralKeys: ProcessEnv exposes this key through an index signature.
  const label = process.env["ENVOY_MACHINE_LABEL"]?.trim();
  return label === undefined || label === "" ? undefined : label;
}
