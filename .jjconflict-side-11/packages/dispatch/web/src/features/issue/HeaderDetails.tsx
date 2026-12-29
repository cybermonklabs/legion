import {
  createContext,
  type ReactNode,
  useContext,
  useEffect,
  useId,
  useRef,
  useState,
} from "react";

import {
  borderDefault,
  dangerText,
  secondaryButtonBorder,
  secondaryButtonHoverBorder,
  secondaryButtonText,
  textMutedOnSurface,
} from "../../theme/shell-classes";
import { useUserPreference } from "../shell/userPreference";

export interface HeaderDetailsRow {
  readonly id: string;
  readonly label: string;
  readonly value: ReactNode;
}

type ReportRefusal = (refusal: string | null) => void;

const RowRefusal = createContext<ReportRefusal | null>(null);

export function useDetailsRefusal(refusal: string | null): void {
  const report = useContext(RowRefusal);
  useEffect(() => {
    report?.(refusal);
  }, [report, refusal]);
}

const readOpen = (stored: string | null) => stored === "open";
const writeOpen = (open: boolean) => (open ? "open" : "closed");

export function HeaderDetails({
  after,
  leading,
  onClose,
  rows,
  trailing,
}: {
  after?: ReactNode;
  leading: ReactNode;
  onClose?: () => void;
  rows: readonly HeaderDetailsRow[];
  trailing?: ReactNode;
}): ReactNode {
  const [open, setOpen] = useUserPreference("issue.details", readOpen, writeOpen);
  const panelId = useId();
  const [refusals, setRefusals] = useState<Readonly<Record<string, string>>>({});
  const reporters = useRef(new Map<string, ReportRefusal>());
  const reporterOf = (id: string): ReportRefusal => {
    let report = reporters.current.get(id);
    if (report === undefined) {
      report = (refusal) =>
        setRefusals((current) => {
          if ((current[id] ?? null) === refusal) return current;
          const { [id]: _gone, ...rest } = current;
          return refusal === null ? rest : { ...rest, [id]: refusal };
        });
      reporters.current.set(id, report);
    }
    return report;
  };
  const refused = open ? [] : rows.filter((row) => refusals[row.id] !== undefined);
  return (
    <>
      <div className="flex min-w-0 flex-wrap items-end justify-between gap-x-4 gap-y-2">
        {leading}
        <div className="ml-auto flex shrink-0 items-center gap-2">
          {trailing}
          <button
            aria-controls={panelId}
            aria-expanded={open}
            className={`min-h-11 shrink-0 rounded-lg px-3 py-2 text-sm font-medium md:min-h-8 md:py-1 ${secondaryButtonBorder} ${secondaryButtonText} ${secondaryButtonHoverBorder}`}
            data-dd-action-name="Issue details"
            onClick={() => {
              if (open) onClose?.();
              setOpen(!open);
            }}
            type="button"
          >
            Details
          </button>
        </div>
      </div>
      {refused.length === 0 ? null : (
        <div className="mt-2 min-w-0 space-y-1" data-testid="issue-details-refusals">
          {refused.map((row) => (
            <p
              className={`text-sm [overflow-wrap:anywhere] ${dangerText}`}
              key={row.id}
              role="alert"
            >
              {row.label}: {refusals[row.id]}
            </p>
          ))}
        </div>
      )}
      <div
        className={`@container mt-3 min-w-0 border-t pt-3 ${borderDefault}`}
        data-testid="issue-details"
        hidden={!open}
        id={panelId}
      >
        <dl className="grid min-w-0 grid-cols-1 gap-x-6 gap-y-2 @min-[56rem]:grid-cols-2">
          {rows.map((row) => (
            <div
              className="flex min-w-0 flex-wrap items-baseline gap-x-3 gap-y-1"
              data-testid={`issue-details-${row.id}`}
              key={row.id}
            >
              <dt className={`w-32 shrink-0 text-sm font-medium ${textMutedOnSurface}`}>
                {row.label}
              </dt>
              <dd className="min-w-0 flex-[1_1_14rem] text-sm [overflow-wrap:anywhere]">
                <RowRefusal.Provider value={reporterOf(row.id)}>{row.value}</RowRefusal.Provider>
              </dd>
            </div>
          ))}
        </dl>
        {after}
      </div>
    </>
  );
}
