const ROLES = [
  ["bg", "bg-bg"],
  ["surface", "bg-surface"],
  ["surface-hover", "bg-surface-hover"],
  ["border", "bg-border"],
  ["border-strong", "bg-border-strong"],
  ["border-choice", "bg-border-choice"],
  ["text", "bg-text"],
  ["text-disabled", "bg-text-disabled"],
  ["text-muted", "bg-text-muted"],
  ["accent", "bg-accent"],
  ["focus", "bg-focus"],
  ["link", "bg-link"],
  ["disclosure", "bg-disclosure"],
  ["primary", "bg-primary"],
  ["primary-hover", "bg-primary-hover"],
  ["on-primary", "bg-on-primary"],
  ["attention", "bg-attention"],
  ["attention-text", "bg-attention-text"],
  ["attention-tint", "bg-attention-tint"],
  ["warning-line", "bg-warning-line"],
  ["danger", "bg-danger"],
  ["callout-danger-line", "bg-callout-danger-line"],
  ["success", "bg-success"],
  ["callout-success-line", "bg-callout-success-line"],
  ["progress", "bg-progress"],
  ["backdrop", "bg-backdrop"],
  ["page-ink", "bg-page-ink"],
  ["page-muted", "bg-page-muted"],
  ["page-paper", "bg-page-paper"],
  ["page-question", "bg-page-question"],
  ["merged", "bg-merged"],
  ["surface-recessed", "bg-surface-recessed"],
  ["badge-info-raised", "bg-badge-info-raised"],
  ["badge-danger-ink", "bg-badge-danger-ink"],
  ["badge-danger-raised", "bg-badge-danger-raised"],
  ["ink-muted", "bg-ink-muted"],
  ["ink-muted-strong", "bg-ink-muted-strong"],
  ["status-pill-ink", "bg-status-pill-ink"],
  ["surface-muted-strong", "bg-surface-muted-strong"],
  ["filter-active-ink", "bg-filter-active-ink"],
] as const;

export const title = "Colour roles";

export function Page() {
  return (
    <section aria-labelledby="theme-heading" className="flex flex-col gap-4">
      <h1 className="text-xl font-semibold" id="theme-heading">
        Colour roles
      </h1>
      <p className="text-text-muted">Each role in the scheme your browser uses.</p>
      <ul className="grid grid-cols-4 gap-4">
        {ROLES.map(([role, swatch]) => (
          <li className="flex items-center gap-2" key={role}>
            <span
              aria-hidden="true"
              className={`size-6 rounded-md border border-border-strong ${swatch}`}
              data-role={role}
            />
            <span>{role}</span>
          </li>
        ))}
      </ul>
    </section>
  );
}
