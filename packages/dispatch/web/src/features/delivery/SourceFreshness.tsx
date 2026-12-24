import { type ReactNode, useEffect, useState } from "react";

import { useLiveSocketState } from "../../api/live-socket";
import {
  connectionDotConnected,
  connectionDotFailed,
  textMutedOnCanvas,
} from "../../theme/classes";
import { dangerText } from "../../theme/shell-classes";
import { type DeliveryFreshness, sourceFreshness } from "./lib/freshness";

export function SourceFreshness({
  freshness,
  readAtMs,
}: {
  freshness: DeliveryFreshness;
  readAtMs: number;
}): ReactNode {
  const live = useLiveSocketState();
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    const id = setInterval(() => setNow(Date.now()), 1000);
    return () => clearInterval(id);
  }, []);

  const rows = sourceFreshness(freshness, now, readAtMs, live);
  const red = rows.filter((row) => row.red);
  const announcement =
    red.length === 0
      ? "Every source is current."
      : `Not current: ${red.map((row) => row.detail).join("; ")}`;

  return (
    <section aria-label="Source freshness">
      <div className="flex flex-wrap items-center gap-x-4 gap-y-1 text-xs">
        {rows.map((row) => (
          <span
            className={`flex min-w-0 items-center gap-1 ${row.red ? dangerText : textMutedOnCanvas}`}
            data-red={row.red}
            data-source={row.name}
            key={row.name}
            title={row.detail}
          >
            <span
              aria-hidden="true"
              className={`h-1.5 w-1.5 shrink-0 rounded-full ${row.red ? connectionDotFailed : connectionDotConnected}`}
            />
            {}
            <span className="truncate">{row.text}</span>
          </span>
        ))}
      </div>
      <p className="sr-only" role="status">
        {announcement}
      </p>
    </section>
  );
}
