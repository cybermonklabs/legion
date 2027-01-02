import {
  type BarSize,
  Chip,
  ChipLink,
  ChipSize,
  ChipText,
  type ChipTone,
  ChoiceChips,
  CONTROL_ROW,
  CONTROL_WRAP,
  PaletteScope,
  type StatedTone,
} from "@legion/design/ui";
import { useState } from "react";

export const title = "Chips";

const SIZES: readonly BarSize[] = ["comfortable", "compact", "toolbar"];
const TONES: readonly ChipTone[] = ["neutral", "muted", "danger"];

const PALETTE = `[data-palette="sample"] {
  --color-surface: var(--color-bg);
  --color-border-strong: var(--color-border-choice);
  --color-text-muted: var(--color-danger);
  --color-primary: var(--color-text);
  --color-surface-muted-strong: var(--color-surface-recessed);
  --color-surface-hover: var(--color-surface-recessed);
  --color-border: var(--color-border-choice);
  --color-ink-muted-strong: var(--color-text);
  --color-on-primary: var(--color-bg);
  --color-success: var(--color-text);
  --color-warning-line: var(--color-danger);
  --color-attention-tint: var(--color-bg);
  --color-attention-text: var(--color-text-muted);
}`;

const CHOICES = ["All", "Failing", "Passing"] as const;

const STATES = [
  ["Approved", "success"],
  ["Awaiting approval", "waiting"],
  ["Changes requested", "refused"],
] as const satisfies readonly (readonly [string, StatedTone])[];

const KINDS = [
  ["Question", "question", "question"],
  ["Blocking", "danger", undefined],
] as const;

const LONG_NAME = "Nightly release pipeline on the shared build cluster";

function PageChips({ name, onPress }: { readonly name: string; readonly onPress: () => void }) {
  const [choice, setChoice] = useState<(typeof CHOICES)[number]>("Failing");
  return (
    <section aria-label={name} className="flex flex-col gap-6">
      <h2 className="font-semibold">{name}</h2>
      <div className={CONTROL_WRAP} data-row="choices">
        {CHOICES.map((label, index) => (
          <Chip
            key={label}
            label={label}
            onClick={() => setChoice(label)}
            selected={choice === label}
            size="page"
            value={index === 0 ? undefined : { value: String(index) }}
          />
        ))}
      </div>
      <div className={CONTROL_WRAP} data-row="kinds">
        {KINDS.map(([label, tone, sign]) =>
          [false, true].map((selected) => (
            <Chip
              key={`${label} ${selected}`}
              label={label}
              onClick={onPress}
              selected={selected}
              sign={sign}
              size="page"
              tone={tone}
            />
          ))
        )}
      </div>
      <ChoiceChips
        choices={CHOICES.map((value) => ({ label: value, value }))}
        marks={{ "data-row": "small choices" }}
        onChange={setChoice}
        smallOnPhone
        value={choice}
      />
      <div className="w-28">
        <ChoiceChips
          choices={CHOICES.map((value) => ({ label: value, value }))}
          marks={{ "data-row": "wrapped choices" }}
          onChange={setChoice}
          value={choice}
        />
      </div>
      <div className="grid w-48" data-row="wide">
        <Chip label="Wide" onClick={onPress} selected={false} size="page" />
      </div>
      <div className={CONTROL_WRAP} data-row="stated">
        <Chip label="3 new replies" onClick={onPress} size="page" />
        <Chip
          label="Owner"
          onClick={onPress}
          size="page"
          title="Change the owner"
          value={{ value: "Ada" }}
          wrap
        />
        <Chip
          label="Planner"
          onClick={onPress}
          removable={{ title: "Remove Planner" }}
          size="page"
          tone="muted"
        />
        <Chip
          label="Silent"
          onClick={onPress}
          removable={{ title: "Remove Silent" }}
          size="page"
          tone="danger"
          wrap
        />
      </div>
      <div className={CONTROL_WRAP} data-row="states">
        {STATES.map(([label, tone]) => (
          <Chip
            key={tone}
            label={label}
            onClick={onPress}
            size="page"
            title={`Reviews: ${label}`}
            tone={tone}
            wrap
          />
        ))}
      </div>
      <div className={CONTROL_WRAP} data-row="text">
        <ChipText label="Owner" size="page" value={{ value: "Ada" }} wrap />
        <ChipText label="Not requested" size="page" tone="draft" wrap />
        <ChipText label="Rewriting…" size="page" tone="muted" />
      </div>
      <div className={CONTROL_WRAP} data-row="size">
        <Chip label="Rewritten" onClick={onPress} size="page" />
        <ChipSize label="Rewritten" />
      </div>
      <div className={CONTROL_WRAP} data-row="line size">
        <ChipText label="1204" tone="label" />
        <ChipSize label="1204" size="line" tone="label" />
      </div>
      <div className={CONTROL_WRAP} data-row="line size with an edge">
        <ChipText label="1204" tone="waiting" />
        <ChipSize label="1204" size="line" tone="waiting" />
      </div>
      <div className={CONTROL_WRAP} data-row="labels">
        <ChipText label="api" tone="label" />
        <ChipText label="2 unread replies" wrap />
        <ChipText tone="status">In progress</ChipText>
        <ChipText label="Read" tight tone="label" />
      </div>
      <div className={CONTROL_WRAP} data-row="links">
        <ChipLink href="#chips" label="CORE-1" tone="info" />
        <ChipLink label="A record that is gone" tone="info" />
      </div>
      <div className="flex w-48 flex-col items-start gap-2" data-row="lines">
        <ChipText label="Approved v1" tone="success" />
        <ChipText label="Not requested" tone="draft" wrap />
        <ChipText label={LONG_NAME} tone="waiting" />
        <ChipText label={LONG_NAME} tone="waiting" wrap />
      </div>
      <div className="grid w-48 grid-flow-col justify-start gap-1" data-row="grid">
        <ChipText label={LONG_NAME} tone="label" />
        <ChipText label={LONG_NAME} tone="waiting" />
      </div>
      <table className="w-48 text-sm" data-row="cell">
        <tbody>
          <tr>
            <td>
              <ChipText label="Awaiting approval" tone="waiting" />
            </td>
            <td>{`${LONG_NAME}, ${LONG_NAME}`}</td>
          </tr>
        </tbody>
      </table>
      <div className="flex w-48 flex-col items-start gap-6" data-row="narrow">
        <Chip label="Owner" onClick={onPress} size="page" value={{ value: LONG_NAME }} wrap />
        <Chip label={LONG_NAME} onClick={onPress} size="page" title={LONG_NAME} />
        <Chip label={LONG_NAME} onClick={onPress} selected={false} size="page" wrap />
        <Chip label="Failing" onClick={onPress} selected={false} size="page" wrap />
      </div>
    </section>
  );
}

export function Page() {
  const [chosen, setChosen] = useState<readonly string[]>([]);
  const [presses, setPresses] = useState(0);
  const press = () => setPresses((count) => count + 1);
  const choose = (name: string) =>
    setChosen((names) =>
      names.includes(name) ? names.filter((one) => one !== name) : [...names, name]
    );
  return (
    <div className="flex flex-col gap-6">
      <h1 className="text-xl font-semibold">Chips</h1>
      <p role="status">Presses: {presses}</p>
      {SIZES.map((size) => (
        <section aria-label={size} className="flex flex-col gap-4" key={size}>
          <h2 className="font-semibold">{size}</h2>
          <div className={CONTROL_ROW}>
            {TONES.map((tone) => (
              <Chip
                key={tone}
                label={`Choose ${tone}`}
                onClick={() => choose(`${size} ${tone}`)}
                selected={chosen.includes(`${size} ${tone}`)}
                size={size}
                tone={tone}
              />
            ))}
          </div>
          <div className={CONTROL_ROW}>
            {TONES.map((tone) => (
              <Chip
                key={tone}
                label={`Selected ${tone}`}
                onClick={press}
                selected
                size={size}
                tone={tone}
              />
            ))}
          </div>
          <div className={CONTROL_ROW}>
            <Chip label="No choice" onClick={press} size={size} />
            <Chip label="Type: Question" onClick={press} removable selected size={size} />
            <Chip aria-disabled label="Held" selected={false} size={size} />
            <Chip aria-disabled label="Held, selected" selected size={size} />
          </div>
          <div className="w-48">
            <Chip
              label="Project: a name too long for the room"
              onClick={press}
              removable
              selected
              size={size}
              title="Project: a name too long for the room"
            />
          </div>
        </section>
      ))}
      <style>{PALETTE}</style>
      <PageChips name="page" onPress={press} />
      <PaletteScope name="sample">
        <PageChips name="page palette" onPress={press} />
      </PaletteScope>
      <fieldset disabled>
        <legend className="font-semibold">Disabled group</legend>
        <Chip label="Off" onClick={press} size="compact" />
      </fieldset>
    </div>
  );
}
