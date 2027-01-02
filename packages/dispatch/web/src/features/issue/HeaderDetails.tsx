import { Button } from "@legion/design/ui";
import {
  createContext,
  type ReactNode,
  useCallback,
  useContext,
  useEffect,
  useId,
  useRef,
  useState,
} from "react";
import { useUserPreference } from "../../hooks/userPreference";
import { borderDefault, dangerText, textMutedOnSurface } from "../../theme/shell-classes";
import { SendStoppedError } from "../writes/keyed-write";

interface RefusedRow {
  readonly label: string;
  readonly refusal: string;
  readonly row: HTMLElement;
}

interface Details {
  readonly onToggle: () => void;
  readonly open: boolean;
  readonly panelId: string;
  readonly refused: Readonly<Record<string, RefusedRow>>;
  readonly report: (id: string, refused: RefusedRow | null) => void;
}

const DetailsContext = createContext<Details | null>(null);

function useDetails(): Details {
  const details = useContext(DetailsContext);
  if (details === null) throw new Error("a part of the header's Details stands outside them");
  return details;
}

const RowRefusal = createContext<((refusal: string | null) => void) | null>(null);

const RowFailure = createContext<((failure: string | null) => void) | null>(null);

export function useDetailsRefusal(words: string | null, ending?: unknown): void {
  const report = useContext(RowRefusal);
  const reportFailure = useContext(RowFailure);
  const refusal = ending instanceof SendStoppedError ? null : words;
  useEffect(() => {
    report?.(refusal);
  }, [report, refusal]);
  useEffect(() => {
    reportFailure?.(words);
  }, [reportFailure, words]);
}

export function RowFailureReport({
  children,
  onFailure,
}: {
  children: ReactNode;
  onFailure: (failure: string | null) => void;
}): ReactNode {
  return <RowFailure.Provider value={onFailure}>{children}</RowFailure.Provider>;
}

const readOpen = (stored: string | null) => stored === "open";
const writeOpen = (open: boolean) => (open ? "open" : "closed");

export function HeaderDetails({
  children,
  onClose,
}: {
  children: ReactNode;
  onClose?: () => void;
}): ReactNode {
  const [open, setOpen] = useUserPreference("issue.details", readOpen, writeOpen);
  const panelId = useId();
  const [refused, setRefused] = useState<Readonly<Record<string, RefusedRow>>>({});
  const report = useCallback(
    (id: string, next: RefusedRow | null) =>
      setRefused((current) => {
        if (current[id]?.refusal === next?.refusal) return current;
        const { [id]: _gone, ...rest } = current;
        return next === null ? rest : { ...rest, [id]: next };
      }),
    []
  );
  const onToggle = () => {
    if (open) onClose?.();
    setOpen(!open);
  };
  return (
    <DetailsContext.Provider value={{ onToggle, open, panelId, refused, report }}>
      {children}
    </DetailsContext.Provider>
  );
}

export function HeaderDetailsToggle(): ReactNode {
  const { onToggle, open, panelId } = useDetails();
  return (
    <Button
      aria-controls={panelId}
      aria-expanded={open}
      data-dd-action-name="Issue details"
      onClick={onToggle}
      variant="ghost"
    >
      Details
    </Button>
  );
}

function Refusals(): ReactNode {
  const { open, refused } = useDetails();
  const rows = Object.entries(refused).sort(([, one], [, other]) =>
    one.row.compareDocumentPosition(other.row) & Node.DOCUMENT_POSITION_FOLLOWING ? -1 : 1
  );
  if (open || rows.length === 0) return null;
  return (
    <div className="mt-2 min-w-0 space-y-1" data-testid="issue-details-refusals">
      {rows.map(([id, { label, refusal }]) => (
        <p className={`text-sm [overflow-wrap:anywhere] ${dangerText}`} key={id} role="alert">
          {label}: {refusal}
        </p>
      ))}
    </div>
  );
}

export function HeaderDetailsPanel({ children }: { children: ReactNode }): ReactNode {
  const { open, panelId } = useDetails();
  return (
    <>
      <Refusals />
      <div
        className={`@container mt-3 min-w-0 border-t pt-3 ${borderDefault}`}
        data-testid="issue-details"
        hidden={!open}
        id={panelId}
      >
        {children}
      </div>
    </>
  );
}

export function HeaderDetailsRows({ children }: { children: ReactNode }): ReactNode {
  return (
    <dl className="grid min-w-0 grid-cols-1 gap-x-6 gap-y-2 xl:any-pointer-coarse:gap-y-4 @min-[56rem]:grid-cols-2">
      {children}
    </dl>
  );
}

export function HeaderDetailsRow({
  children,
  id,
  label,
}: {
  children: ReactNode;
  id: string;
  label: string;
}): ReactNode {
  const { report } = useDetails();
  const row = useRef<HTMLDivElement>(null);
  const reportRefusal = useCallback(
    (refusal: string | null) =>
      report(
        id,
        refusal === null || row.current === null ? null : { label, refusal, row: row.current }
      ),
    [id, label, report]
  );
  return (
    <div
      className="flex min-w-0 flex-wrap items-baseline gap-x-3 gap-y-1"
      data-testid={`issue-details-${id}`}
      ref={row}
    >
      <dt className={`w-32 shrink-0 text-sm font-medium ${textMutedOnSurface}`}>{label}</dt>
      <dd className="min-w-0 flex-[1_1_14rem] text-sm [overflow-wrap:anywhere]">
        <RowRefusal.Provider value={reportRefusal}>{children}</RowRefusal.Provider>
      </dd>
    </div>
  );
}
