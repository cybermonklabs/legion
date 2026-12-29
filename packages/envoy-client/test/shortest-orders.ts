const isWithin = (shorter: readonly string[], longer: readonly string[]): boolean => {
  let at = 0;
  for (const step of longer) if (step === shorter[at]) at += 1;
  return at === shorter.length;
};

/** Each fault with its shortest orders: none of them holds another order of the same fault. */
export class ShortestOrders<Step extends string> {
  readonly #orders = new Map<string, (readonly Step[])[]>();

  isKnown(fault: string, order: readonly Step[]): boolean {
    return this.#orders.get(fault)?.some((shorter) => isWithin(shorter, order)) === true;
  }

  add(fault: string, order: readonly Step[]): void {
    if (this.isKnown(fault, order)) return;
    const known = this.#orders.get(fault);
    if (known === undefined) this.#orders.set(fault, [order]);
    else known.push(order);
  }

  entries(): readonly (readonly [fault: string, orders: readonly (readonly Step[])[]])[] {
    return [...this.#orders];
  }

  lines(): readonly string[] {
    return this.entries().map(
      ([fault, orders]) => `${fault}: ${orders.map((order) => order.join(" > ")).join(" | ")}`
    );
  }
}
