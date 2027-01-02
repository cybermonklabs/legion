export interface FieldMenuChoice {
  readonly label: string;
  readonly value: string;
}

interface FieldBase {
  readonly id: string;
  readonly label: string;
  readonly name?: string;
}

export interface PickManyField extends FieldBase {
  readonly kind: "many";
  readonly emptyMessage: string;
  readonly error?: string | null;
  readonly loadingMessage?: string;
  readonly none?: string;
  readonly onChange: (next: readonly string[]) => void;
  readonly onClear?: () => void;
  readonly onQueryChange?: (query: string) => void;
  readonly optionDetail?: (value: string) => string | undefined;
  readonly optionDetailLabel?: (value: string) => string | undefined;
  readonly optionLabel?: (value: string) => string;
  readonly options: readonly string[];
  readonly people?: (logins: readonly string[]) => readonly string[];
  readonly searchLabel?: string;
  readonly selected: readonly string[];
  readonly single?: boolean;
  readonly typed?: (words: string) => string;
  readonly value?: string;
}

export interface PickOneField extends FieldBase {
  readonly kind: "one";
  readonly onChange: (value: string) => void;
  readonly onChosenPress?: (value: string) => void;
  readonly options: readonly FieldMenuChoice[];
  readonly value: string;
}

export interface RemoveField extends FieldBase {
  readonly kind: "remove";
  readonly onRemove: () => void;
  readonly value: string;
}

export interface DayField extends FieldBase {
  readonly kind: "day";
  readonly day: string;
  readonly onChange: (day: string) => void;
  readonly value: string | undefined;
}

export interface LinkField extends FieldBase {
  readonly kind: "link";
  readonly to: string;
  readonly value: string;
}

export type MenuField = DayField | LinkField | PickManyField | PickOneField | RemoveField;

export interface FieldGroupFoot {
  readonly label: string;
  readonly onPress: () => void;
}

export interface FieldGroup {
  readonly fields: readonly MenuField[];
  readonly foot?: FieldGroupFoot;
  readonly heading?: string;
  readonly id: string;
}

export const VALUE_ROOM = 18;

export function valueWords(words: readonly string[], none: string): string {
  const [first, ...rest] = words;
  if (first === undefined) return none;
  if (rest.length === 0) return first;
  const joined = words.join(", ");
  return joined.length <= VALUE_ROOM ? joined : `${first} +${rest.length}`;
}

export function fieldValue(field: MenuField): string | undefined {
  switch (field.kind) {
    case "many": {
      if (field.value !== undefined) return field.value;
      const label = field.optionLabel ?? ((value: string) => value);
      return field.selected.length === 0 ? undefined : valueWords(field.selected.map(label), "");
    }
    case "one":
      return field.options.find((option) => option.value === field.value)?.label;
    default:
      return field.value;
  }
}
