import { deepStrictEqual } from "node:assert/strict";

export type ProtectedPull = {
  repository: string;
  number: number;
  head: string;
  merge: string;
  state: string;
  base: string;
  protected: boolean;
};

function deliveryFields(pull: ProtectedPull): ProtectedPull {
  return {
    repository: pull.repository,
    number: pull.number,
    head: pull.head,
    merge: pull.merge,
    protected: pull.protected,
    base: pull.base,
    state: pull.state,
  };
}

export function assertProtectedPull(rows: readonly ProtectedPull[], pull: ProtectedPull): void {
  const stored = rows.filter(
    (row) => row.repository === pull.repository && row.number === pull.number
  );
  deepStrictEqual(stored.map(deliveryFields), [deliveryFields(pull)]);
}
