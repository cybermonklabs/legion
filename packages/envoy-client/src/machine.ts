import { hostname } from "node:os";

export function machineID(): string {
  return process.env["ENVOY_MACHINE_ID"] || process.env["AGENTBOX_HOST"] || hostname();
}

export function machineLabel(): string | undefined {
  const label = process.env["ENVOY_MACHINE_LABEL"]?.trim();
  return label === undefined || label === "" ? undefined : label;
}
