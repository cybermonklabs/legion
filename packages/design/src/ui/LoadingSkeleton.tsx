const surfaceLook = {
  panel: "space-y-3 rounded-lg border border-border bg-surface p-4",
  navigation: "mt-6 space-y-2",
  content: "space-y-3",
};

export function LoadingSkeleton({
  label,
  surface = "panel",
}: {
  readonly label: string;
  readonly surface?: keyof typeof surfaceLook;
}) {
  const line = surface === "navigation" ? "bg-rail-raised" : "bg-surface-muted";
  return (
    <div
      aria-busy="true"
      aria-label={label}
      className={surfaceLook[surface]}
      role="status"
    >
      <div aria-hidden="true" className={`h-4 animate-pulse rounded-md ${line}`} />
      <div aria-hidden="true" className={`h-4 animate-pulse rounded-md ${line}`} />
      <div
        aria-hidden="true"
        className={`h-4 animate-pulse rounded-md ${line} ${surface === "panel" ? "w-2/3" : ""}`}
      />
      {surface === "navigation" ? (
        <div aria-hidden="true" className={`h-4 animate-pulse rounded-md ${line}`} />
      ) : null}
    </div>
  );
}

export function LoadingText({
  as: Tag = "p",
  children,
  className,
  tone = "muted",
  id,
  "data-testid": testId,
}: {
  readonly as?: "p" | "span";
  readonly children: string;
  readonly className?: string;
  readonly tone?: "muted" | "inherit";
  readonly id?: string;
  readonly "data-testid"?: string;
}) {
  return (
    <Tag
      aria-label={children}
      className={[className, tone === "muted" && "text-ink-muted"].filter(Boolean).join(" ") || undefined}
      data-testid={testId}
      id={id}
      role="status"
    >
      {children}
    </Tag>
  );
}
