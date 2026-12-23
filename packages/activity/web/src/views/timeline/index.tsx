import type { ViewProps } from "../../routes";

export function Timeline({ tree }: ViewProps) {
  return (
    <section className="flex min-h-0 flex-1 flex-col gap-3">
      <div>
        <h1 className="text-xl font-semibold tracking-tight">What happened in this issue tree?</h1>
        <p className="text-sm text-text-muted">{tree.nodes.length} issues in scope</p>
      </div>
      <ul className="min-h-0 overflow-auto rounded-lg border border-border bg-surface">
        {tree.nodes.map((node) => (
          <li
            key={node.key}
            className="flex gap-3 border-b border-border px-3 py-2 text-sm last:border-b-0"
          >
            <span className="shrink-0 font-medium">{node.key}</span>
            <span className="min-w-0 truncate text-text-muted">{node.title}</span>
          </li>
        ))}
      </ul>
    </section>
  );
}
