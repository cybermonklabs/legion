import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useEffect, useState } from "react";

import { ApiError, api } from "../../api/client";
import { claimAhead, readContext, readingAs } from "../../api/read-purpose";
import { timeTitle } from "../../components/list/age";
import { dangerText, textSecondaryOnCanvas } from "../../theme/shell-classes";

export function LegionBoardLease({ project }: { project: string }): ReactNode {
  const { data, error } = useQuery({
    queryKey: ["project-daemon-lease", project],
    queryFn: async ({ signal }) => {
      const context = readContext();
      const start = claimAhead(context, signal);
      if (start !== undefined) await start;
      const startedAt = performance.now();
      const lease = await readingAs(context, () => api.getLegionDaemonLease(project, signal));
      if (!lease.last_check_in_at || !lease.lease_until || !lease.lease_checked_at) return null;
      const remaining = Date.parse(lease.lease_until) - Date.parse(lease.lease_checked_at);
      return { checkIn: lease.last_check_in_at, offlineAt: startedAt + remaining };
    },
    refetchInterval: 30_000,
    refetchOnMount: "always",
    retry: false,
  });
  const offlineAt = data?.offlineAt;
  const [expiredAt, setExpiredAt] = useState<number>();

  useEffect(() => {
    if (offlineAt === undefined || !Number.isFinite(offlineAt)) return;
    const remaining = offlineAt - performance.now();
    const timer = setTimeout(() => setExpiredAt(offlineAt), Math.max(0, Math.ceil(remaining)));
    return () => clearTimeout(timer);
  }, [offlineAt]);

  if (data == null || (error instanceof ApiError && [401, 403, 404].includes(error.status))) {
    return null;
  }
  const { checkIn } = data;
  const showingOnline = data.offlineAt > performance.now() && data.offlineAt !== expiredAt;
  return (
    <p
      aria-label="Legion daemon"
      className={`mb-3 flex flex-wrap gap-x-2 text-sm ${textSecondaryOnCanvas}`}
      role="status"
    >
      <span className={showingOnline ? undefined : dangerText}>
        Legion daemon {showingOnline ? "online" : "offline"}
      </span>
      <span>
        Last check-in <time dateTime={checkIn}>{timeTitle(new Date(checkIn))}</time>
      </span>
    </p>
  );
}
