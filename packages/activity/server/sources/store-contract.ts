export class StoreResponseError extends Error {
  constructor(
    readonly status: number,
    readonly clickHouseCode?: number,
    readonly storeText = "",
    readonly replicaBackend?: string
  ) {
    super(
      clickHouseCode === undefined
        ? `The activity store read failed (HTTP ${status}).`
        : `The activity store read failed (ClickHouse ${clickHouseCode}).`
    );
  }
}

export const storeVisibilityMarginMs = 15 * 60_000;
