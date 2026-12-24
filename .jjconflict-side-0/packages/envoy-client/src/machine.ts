import { hostname } from "node:os";

export function machineID(): string {
  // biome-ignore lint/complexity/useLiteralKeys: ProcessEnv exposes this key through an index signature.
  return process.env["ENVOY_MACHINE_ID"] || process.env["AGENTBOX_HOST"] || hostname();
}

export function machineLabel(): string | undefined {
  // biome-ignore lint/complexity/useLiteralKeys: ProcessEnv exposes this key through an index signature.
  const label = process.env["ENVOY_MACHINE_LABEL"]?.trim();
  return label === undefined || label === "" ? undefined : label;
}
