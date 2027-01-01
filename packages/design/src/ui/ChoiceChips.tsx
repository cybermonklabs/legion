import { Chip, type ChoiceTone } from "./Chip";
import { CONTROL_WRAP } from "./control-size";

interface ChoiceChip<Value extends string = string> {
  readonly label: string;
  readonly marks?: Readonly<Record<`data-${string}`, string>>;
  readonly value: Value;
  readonly tone?: ChoiceTone;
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
    <Row {...marks} aria-label={label} className={`${CONTROL_WRAP} min-w-0`}>
      {choices.map((choice) => (
        <Chip
          {...choice.marks}
          key={choice.value}
          label={choice.label}
          onClick={() => onChange(choice.value)}
          selected={choice.value === value}
          size="page"
          smallOnPhone={smallOnPhone}
          tone={choice.tone}
        />
      ))}
    </Row>
  );
}
