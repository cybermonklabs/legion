export type HoldNotice =
  | { readonly kind: "held"; readonly epoch: bigint }
  | { readonly kind: "pending" }
  | { readonly kind: "lost"; readonly holder?: string }
  | { readonly kind: "not-allowed" };
