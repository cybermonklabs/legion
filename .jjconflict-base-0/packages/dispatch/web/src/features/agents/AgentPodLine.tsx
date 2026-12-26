import type { ReactNode } from "react";
import type { AgentPodRow } from "../../api/types";
import { Timestamp } from "../../components/list/age";
import { textMutedOnCanvas } from "../../theme/classes";
import { linkHoverText, linkText } from "../../theme/shell-classes";

const STATE_LABELS: Record<AgentPodRow["state"], string> = {
  ended: "ended",
  evicted: "evicted",
  killed_for_memory: "killed for memory",
  pending: "pending",
  restarting: "restarting",
  running: "running",
  unknown: "state unknown",
};

const GIB = 2 ** 30;

function gib(bytes: number): string {
  return (bytes / GIB).toFixed(bytes < 10 * GIB ? 2 : 1);
}

function limitText(
  name: string,
  used: number | null,
  limit: number | null,
  format: (value: number) => string,
  unit: string
): string {
  const shown = (value: number | null) => (value === null ? "?" : format(value));
  return `${name} ${shown(used)}/${shown(limit)}${unit}`;
}

function readAt(what: string, at: string | null): string {
  return at === null ? `${what} not read yet` : `${what} read at ${at}`;
}

export function AgentPodLine({ pod }: { pod: AgentPodRow }): ReactNode {
  const seriesReadTitle = readAt("series", pod.measured_at);
  return (
    <div
      className={`flex flex-wrap items-center gap-x-3 gap-y-1 px-3 pb-1.5 text-xs ${textMutedOnCanvas}`}
      data-agent-pod={pod.pod}
    >
      <span data-pod-state={pod.state} title={`${pod.pod} · ${seriesReadTitle}`}>
        {STATE_LABELS[pod.state]}
        {pod.restarts === null || pod.restarts === 0 ? null : ` · ${pod.restarts} restarts`}
      </span>
      <span data-pod-last-turn="" title={readAt("model calls", pod.turns_read_at)}>
        {pod.last_turn_at !== null ? (
          <>
            last turn <Timestamp at={pod.last_turn_at} />
          </>
        ) : pod.turns_read_at === null ? (
          "last turn not read yet"
        ) : (
          "no model call in 7 days"
        )}
      </span>
      <span data-pod-cpu="" title={seriesReadTitle}>
        {limitText(
          "CPU",
          pod.cpu_cores,
          pod.cpu_limit_cores,
          (cores) => cores.toFixed(2),
          " cores"
        )}
      </span>
      <span data-pod-memory="" title={seriesReadTitle}>
        {limitText("memory", pod.memory_bytes, pod.memory_limit_bytes, gib, " GiB")}
      </span>
      <span data-pod-disk="" title={seriesReadTitle}>
        {limitText("disk", pod.disk_bytes, pod.disk_limit_bytes, gib, " GiB")}
      </span>
      <span data-pod-spend="" title={readAt("spend", pod.spend_read_at)}>
        {pod.spend_usd === null ? "spend not read yet" : `spend $${pod.spend_usd.toFixed(2)}`}
      </span>
      {pod.logs_url === null ? null : (
        <a
          className={`underline ${linkText} ${linkHoverText}`}
          data-pod-logs=""
          href={pod.logs_url}
          rel="noreferrer"
          target="_blank"
        >
          Logs
        </a>
      )}
    </div>
  );
}
