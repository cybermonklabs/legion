export function tmuxServer(value: string | undefined): {
  readonly serverPid: string;
  readonly socket: string;
} {
  const parts = (value ?? "").split(",");
  return { serverPid: parts.at(-2) ?? "", socket: parts.slice(0, -2).join(",") };
}
