type CanonicalCost = { displayed: number } & (
  | { micros: bigint; reason: null }
  | { micros: null; reason: string }
);

export const microDollars = 1_000_000n;
const numericCostLimit = 2n ** 33n * microDollars;

/** Round the shortest decimal representation of a finite cost to six places, half away from zero. */
export function canonicalCost(usd: number, claimed?: string): CanonicalCost {
  const parts = /^(\d+)(?:\.(\d+))?(?:e([+-]\d+))?$/.exec(String(Math.abs(usd)));
  if (parts === null)
    return { displayed: usd, micros: null, reason: "The model cost is not finite." };
  const [, whole, fraction = "", power = "0"] = parts;
  const scale = fraction.length - Number(power);
  const digits = BigInt(`${whole}${fraction}`);
  const numerator = scale >= 0 ? digits : digits * 10n ** BigInt(-scale);
  const denominator = scale >= 0 ? 10n ** BigInt(scale) : 1n;
  const magnitude = (2n * numerator * microDollars + denominator) / (2n * denominator);
  const negative = usd < 0 && magnitude > 0n;
  const micros = negative ? -magnitude : magnitude;
  const dollars = magnitude / microDollars;
  const tail = String(magnitude % microDollars).padStart(6, "0");
  const displayed = Number(`${negative ? "-" : ""}${dollars}.${tail}`);

  const exact = typeof claimed === "string" ? /^(-?)(\d+)(?:\.(\d{1,6}))?$/.exec(claimed) : null;
  if (claimed !== undefined && exact === null)
    return {
      displayed,
      micros: null,
      reason: "The item route gives an invalid exact decimal model cost.",
    };

  if (magnitude >= numericCostLimit)
    return {
      displayed,
      micros: null,
      reason:
        "The exact model cost cannot be shown to six decimal places at a magnitude of at least 8,589,934,592 USD.",
    };

  if (exact !== null) {
    const [, sign = "", whole = "0", fraction = ""] = exact;
    if (BigInt(`${sign}${whole}${fraction.padEnd(6, "0")}`) !== micros)
      return {
        displayed,
        micros: null,
        reason: "The exact model cost does not match the model cost rounded to six decimal places.",
      };
  }
  return { displayed, micros, reason: null };
}
