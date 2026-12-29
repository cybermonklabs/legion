export function outage(status: number): boolean {
  return status >= 500 || status === 408 || status === 429;
}

export function mayHaveReachedServer(status: number): boolean {
  return status >= 500 || status === 408;
}

export function retryAfterMs(headers: Headers, now: number = Date.now()): number {
  const value = headers.get("Retry-After")?.trim() ?? "";
  if (/^\d+$/.test(value)) return Number(value) * 1_000;
  const at = Date.parse(value);
  return Number.isNaN(at) ? 0 : Math.max(0, at - now);
}

export function isAttachment(headers: Headers): boolean {
  const [type = ""] = (headers.get("Content-Disposition") ?? "").split(";");
  return type.trim().toLowerCase() === "attachment";
}
