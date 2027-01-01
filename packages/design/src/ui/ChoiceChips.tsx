import { Chip } from "./Chip";
import { CONTROL_CLEARANCE } from "./control-size";
import type { MarkedValue } from "./marked-value";

export interface ChoiceChip<Value extends string = string> {
  readonly count?: MarkedValue;
  readonly label: string;
  readonly marks?: Readonly<Record<`data-${string}`, string>>;
  readonly value: Value;
}

export interface ChoiceChipsProps<Value extends string = string> {
  readonly choices: readonly ChoiceChip<Value>[];
  readonly label?: string;
  readonly onChange: (value: NoInfer<Value>) => void;
  readonly smallOnPhone?: boolean;
  readonly value: NoInfer<Value>;
}

export function ChoiceChips<Value extends string>({
  choices,
  label,
  onChange,
  smallOnPhone = false,
  value,
  ...marks
}: ChoiceChipsProps<Value>) {
  const Row = label === undefined ? "div" : "fieldset";
  return (
    <Row
      {...marks}
      aria-label={label}
      className={`flex min-w-0 flex-wrap items-center gap-2 ${CONTROL_CLEARANCE}`}
    >
      {choices.map((choice) => (
        <Chip
          {...choice.marks}
          key={choice.value}
          label={choice.label}
          onClick={() => onChange(choice.value)}
          selected={choice.value === value}
          size="page"
          smallOnPhone={smallOnPhone}
          value={choice.count}
        />
      ))}
    </Row>
  );
}
