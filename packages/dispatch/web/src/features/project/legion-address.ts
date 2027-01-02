export const trimmedLegionAddress = (typed: string): string => typed.trim().replace(/\/$/, "");

const NOT_AN_ADDRESS = "Write an http or https address with a host and no path.";

export function legionAddressRefusal(typed: string): string | undefined {
  const address = trimmedLegionAddress(typed);
  let parsed: URL;
  try {
    parsed = new URL(address);
  } catch {
    return NOT_AN_ADDRESS;
  }
  if (
    (parsed.protocol !== "http:" && parsed.protocol !== "https:") ||
    parsed.host === "" ||
    (parsed.pathname !== "" && parsed.pathname !== "/")
  ) {
    return NOT_AN_ADDRESS;
  }
  return parsed.username !== "" ||
    parsed.password !== "" ||
    address.includes("?") ||
    parsed.hash !== ""
    ? "Leave out the user, the password, the query and the fragment."
    : undefined;
}
