export interface BarActionRefusal {
  readonly id: string;
  readonly words: string;
}

export interface BarActionChoice {
  readonly checked?: boolean;
  readonly label: string;
  readonly onPress: (opener?: HTMLElement) => void;
  readonly refusal?: BarActionRefusal;
}

export interface MoreRowChoice extends BarActionChoice {
  readonly held?: boolean;
  readonly href?: string;
  readonly name?: string;
  readonly opens?: "dialog";
}
