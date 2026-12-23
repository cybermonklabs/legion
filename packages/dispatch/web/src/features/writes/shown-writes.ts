import type { Write } from "./write-store";

export function waitingToSend(row: Write): boolean {
  return row.status === "queued" && !row.sent;
}

export function heldForSignOut(row: Write): boolean {
  return row.signingOutElsewhere && row.status !== "refused";
}

export function uploadedPercent(row: Write): number | undefined {
  return (row.status === "sending" || row.status === "late") && !row.retried
    ? row.uploaded
    : undefined;
}
