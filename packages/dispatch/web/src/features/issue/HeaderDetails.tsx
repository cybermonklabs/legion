import { Button } from "@legion/design/components/Button";
import {
  borderDefault,
  dangerText,
  textMutedOnSurface,
} from "@legion/design/theme/shell-classes";
import {
  createContext,
  type ReactNode,
  useCallback,
  useContext,
  useEffect,
  useId,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { useUserPreference } from "../shell/userPreference";

type ReportRefusal = (refusal: string | null) => void;

/** Each Details value reports data only; the panel owns the closed-row refusal line. */
const RowRefusal = createContext<ReportRefusal | null>(null);

/** A refused write remains visible under the header while its Details row is hidden. */
export function useDetailsRefusal(refusal: string | null): void {
  const report = useContext(RowRefusal);
  useEffect(() => {
    report?.(refusal);
  }, [report, refusal]);
}

interface DetailsRefusal {
  readonly label: string;
  readonly message: string;
}

interface DetailsState {
  readonly open: boolean;
  readonly panelId: string;
  readonly toggle: () => void;
  readonly refusals: Readonly<Record<string, DetailsRefusal>>;
  readonly rowOrder: readonly string[];
  readonly registerRow: (id: string) => () => void;
  readonly report: (id: string, label: string, refusal: string | null) => void;
}

const DetailsContext = createContext<DetailsState | null>(null);

function useDetails(): DetailsState {
  const details = useContext(DetailsContext);
  if (details === null) throw new Error("A Details part must be inside HeaderDetails.");
  return details;
}

const readOpen = (stored: string | null) => stored === "open";
const writeOpen = (open: boolean) => (open ? "open" : "closed");

/**
 * Owns the reader's Details disclosure and its typed refusal data. The header composes its
 * labels, actions, toggle and panel as ordinary children in their reading order. Closing calls
 * onClose so the route and parent discard unsaved edits. The panel stays mounted while hidden,
 * preserving pending writes and refusals. The browser keeps the reader's issue.details choice.
 */
export function HeaderDetails({
  children,
  onClose,
}: {
  children: ReactNode;
  onClose?: () => void;
}): ReactNode {
  const [open, setOpen] = useUserPreference("issue.details", readOpen, writeOpen);
  const panelId = useId();
  const rowOrder = useRef<string[]>([]);
  const registerRow = useCallback((id: string) => {
    rowOrder.current.push(id);
    return () => {
      const index = rowOrder.current.indexOf(id);
      if (index !== -1) rowOrder.current.splice(index, 1);
    };
  }, []);
  const [refusals, setRefusals] = useState<Readonly<Record<string, DetailsRefusal>>>({});
  const report = useCallback((id: string, label: string, refusal: string | null) => {
    setRefusals((current) => {
      if (current[id]?.message === refusal && current[id]?.label === label) return current;
      if (refusal === null && current[id] === undefined) return current;
      const { [id]: _gone, ...rest } = current;
      return refusal === null ? rest : { ...current, [id]: { label, message: refusal } };
    });
  }, []);
  return (
    <DetailsContext.Provider
      value={{
        open,
        panelId,
        refusals,
        rowOrder: rowOrder.current,
        registerRow,
        report,
        toggle: () => {
          if (open) onClose?.();
          setOpen(!open);
        },
      }}
    >
      {children}
    </DetailsContext.Provider>
  );
}

/** The fixed disclosure, after the header's labels and actions. */
export function HeaderDetailsToggle(): ReactNode {
  const { open, panelId, toggle } = useDetails();
  return (
    <Button
      aria-controls={panelId}
      aria-expanded={open}
      className="min-h-11 shrink-0 px-3 py-2 md:min-h-8 md:py-1"
      data-dd-action-name="Issue details"
      onClick={toggle}
    >
      Details
    </Button>
  );
}

/** The hidden-but-mounted properties and their auxiliary panels, after the header's last line. */
export function HeaderDetailsPanel({ children }: { children: ReactNode }): ReactNode {
  const { open, panelId, refusals, rowOrder } = useDetails();
  const refused = open
    ? []
    : Object.entries(refusals).sort(
        ([left], [right]) => rowOrder.indexOf(left) - rowOrder.indexOf(right)
      );
  return (
    <>
      {refused.length === 0 ? null : (
        <div className="mt-2 min-w-0 space-y-1" data-testid="issue-details-refusals">
          {refused.map(([id, refusal]) => (
            <p className={`type-body [overflow-wrap:anywhere] ${dangerText}`} key={id} role="alert">
              {refusal.label}: {refusal.message}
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
        {children}
      </div>
    </>
  );
}

/** One labelled property. A 14 rem basis keeps its value beside the label only while it fits. */
export function HeaderDetailsRow({
  children,
  id,
  label,
}: {
  children: ReactNode;
  id: string;
  label: string;
}): ReactNode {
  const { report, registerRow } = useDetails();
  useLayoutEffect(() => registerRow(id), [id, registerRow]);
  const reportRefusal = useCallback(
    (refusal: string | null) => report(id, label, refusal),
    [id, label, report]
  );
  useEffect(() => () => report(id, label, null), [id, label, report]);
  return (
    <div
      className="flex min-w-0 flex-wrap items-baseline gap-x-3 gap-y-1"
      data-testid={`issue-details-${id}`}
    >
      <dt className={`w-32 shrink-0 type-body font-medium ${textMutedOnSurface}`}>{label}</dt>
      <dd className="min-w-0 flex-1 basis-56 type-body [overflow-wrap:anywhere]">
        <RowRefusal.Provider value={reportRefusal}>{children}</RowRefusal.Provider>
      </dd>
    </div>
  );
}
