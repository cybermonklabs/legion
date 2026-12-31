import { CONTROL_WRAP, PaletteScope, StateChip } from "@legion/design/ui";
import { useState } from "react";

export const title = "State chips";

const PALETTE = `[data-palette="sample"] {
  --color-surface: var(--color-page-paper);
  --color-surface-hover: var(--color-page-mark);
  --color-border-strong: var(--color-page-hair);
  --color-text-muted: var(--color-page-muted);
  --color-accent: var(--color-page-ink);
  --color-primary: var(--color-page-ink);
  --color-on-primary: var(--color-page-paper);
  --color-success: var(--color-page-passed);
  --color-danger: var(--color-page-failed);
}`;

const CHOICES = ["All", "Failing", "Passing"] as const;

const LONG_NAME = "Nightly release pipeline on the shared build cluster";

function Chips({ onPress, name }: { onPress: (label: string) => void; name: string }) {
  const [choice, setChoice] = useState<string>("Failing");
  return (
    <div className="flex flex-col gap-6" data-set={name}>
      <div className={CONTROL_WRAP} data-row="states">
        <StateChip label="3 unread replies" onClick={() => onPress("replies")} />
        <StateChip label="Draft" onClick={() => onPress("Draft")} tone="draft" />
        <StateChip
          aria-haspopup="dialog"
          label="Approved v2"
          onClick={() => onPress("Approved")}
          tone="success"
        />
        <StateChip label="Changes requested" onClick={() => onPress("Changes")} tone="danger" />
        <StateChip aria-disabled label="Held" onClick={() => onPress("Held")} />
      </div>
      <div className={CONTROL_WRAP} data-row="choices">
        {CHOICES.map((label, index) => (
          <StateChip
            chosen={choice === label}
            key={label}
            label={label}
            onClick={() => setChoice(label)}
            value={index + 1}
          />
        ))}
      </div>
      <div className="flex w-48 flex-col items-start gap-6" data-row="narrow">
        <StateChip label="Owner" onClick={() => onPress("Owner")} value={LONG_NAME} wrap />
        <StateChip
          label={LONG_NAME}
          onClick={() => onPress("Removed")}
          removable
          title={`Remove ${LONG_NAME}`}
          tone="danger"
        />
        <StateChip label="Parent" onClick={() => onPress("Parent")} value={LONG_NAME} />
      </div>
    </div>
  );
}

export function Page() {
  const [pressed, setPressed] = useState("nothing");
  return (
    <div className="flex max-w-xl flex-col gap-8 text-sm">
      <style>{PALETTE}</style>
      <h1 className="text-xl font-semibold">{title}</h1>
      <Chips name="theme" onPress={setPressed} />
      <PaletteScope name="sample">
        <Chips name="palette" onPress={setPressed} />
      </PaletteScope>
      <p role="status">Pressed: {pressed}</p>
    </div>
  );
}
