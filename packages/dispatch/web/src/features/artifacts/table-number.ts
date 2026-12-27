export function isTableNumber(text: string): boolean {
  const number = Number(text);
  return Number.isFinite(number) || (Math.abs(number) === Infinity && !text.trim().endsWith("Infinity"));
}

function decimalParts(text: string): { sign: number; magnitude: bigint; digits: string } {
  const trimmed = text.trim();
  const decimal = /^0[xob]/i.test(trimmed) ? BigInt(trimmed).toString() : trimmed;
  const negative = decimal.startsWith("-");
  const unsigned = negative || decimal.startsWith("+") ? decimal.slice(1) : decimal;
  const [mantissa = "", exponent = "0"] = unsigned.split(/[eE]/);
  const [integer = "", fraction = ""] = mantissa.split(".");
  const digits = `${integer}${fraction}`.replace(/^0+/, "");
  if (digits.length === 0) return { sign: 0, magnitude: 0n, digits };

  let end = digits.length;
  while (digits[end - 1] === "0") end -= 1;
  return {
    sign: negative ? -1 : 1,
    magnitude: BigInt(exponent) + BigInt(digits.length - fraction.length),
    digits: digits.slice(0, end),
  };
}

/** Compare numeric cells exactly when conversion to Number makes two values equal. */
export function compareTableNumbers(left: string, right: string): number {
  if (left === right) return 0;
  const roundedLeft = Number(left);
  const roundedRight = Number(right);
  if (roundedLeft !== roundedRight) return roundedLeft < roundedRight ? -1 : 1;

  const a = decimalParts(left);
  const b = decimalParts(right);
  if (a.sign !== b.sign) return a.sign - b.sign;
  if (a.magnitude !== b.magnitude) return a.magnitude < b.magnitude ? -a.sign : a.sign;
  if (a.digits === b.digits) return 0;
  return a.digits < b.digits ? -a.sign : a.sign;
}
