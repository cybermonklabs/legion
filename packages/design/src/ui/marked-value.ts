export interface MarkedValue {
  readonly value: string;
  readonly marks?: Readonly<Record<`data-${string}`, string>>;
}
