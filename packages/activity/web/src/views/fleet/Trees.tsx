import { type ReactNode, useState } from "react";
import type { FleetNode, FleetTree } from "../../../../shared/fleet";

const dollars = new Intl.NumberFormat(undefined, {
  style: "currency",
  currency: "USD",
  maximumFractionDigits: 0,
});

function Branch({
  label,
  children,
  className,
}: {
  label: ReactNode;
  children: ReactNode;
  className?: string;
}) {
  const [open, setOpen] = useState(false);
  return (
    <details className={className} onToggle={(event) => setOpen(event.currentTarget.open)}>
      <summary className="cursor-pointer rounded px-1 py-1">{label}</summary>
      {open && children}
    </details>
  );
}

function Nodes({ nodes }: { nodes: FleetNode[] }) {
  return (
    <ul className="ml-2 space-y-1 border-l border-border pl-3">
      {nodes.map((node) => (
        <li key={node.id} className="text-sm">
          {node.children.length ? (
            <Branch label={<NodeLabel node={node} />}>
              <Nodes nodes={node.children} />
            </Branch>
          ) : (
            <div className="px-1 py-1">
              <NodeLabel node={node} />
            </div>
          )}
        </li>
      ))}
    </ul>
  );
}

function NodeLabel({ node }: { node: FleetNode }) {
  return (
    <>
      <span className="break-words" title={node.id}>
        {node.title}
      </span>
      {node.running && <span className="ml-2 text-xs text-text-muted">Running</span>}
    </>
  );
}

export function Trees({ trees }: { trees: FleetTree[] }) {
  return (
    <section aria-label="Launch trees" className="min-h-0 flex-1 space-y-2 overflow-auto">
      <p className="px-1 text-sm text-text-muted">
        Stored parent links for the selected window. Spend is an estimate, not a bill.
      </p>
      {trees.map(({ root, descendants, running, usage }) => (
        <Branch
          key={root.id}
          className="rounded-lg border border-border bg-surface px-3 py-2 open:pb-3"
          label={
            <>
              <span className="ml-1 break-words font-medium" title={root.id}>
                {root.title}
              </span>
              <span className="mt-1 block pl-5 text-sm text-text-muted">
                {descendants} {descendants === 1 ? "descendant" : "descendants"} · {running} running
                ·{" "}
                {usage?.priced
                  ? `${usage.usd > 0 && usage.usd < 1 ? "< $1" : dollars.format(usage.usd)} estimated`
                  : "Spend not recorded"}
                {usage?.unpriced ? ` · ${usage.unpriced} unpriced` : ""}
              </span>
            </>
          }
        >
          <div className="mt-2">
            <Nodes nodes={root.children} />
          </div>
        </Branch>
      ))}
      {!trees.length && (
        <p className="rounded-lg border border-border bg-surface p-5 text-sm text-text-muted">
          No launch tree was recorded for the running sessions shown.
        </p>
      )}
    </section>
  );
}
