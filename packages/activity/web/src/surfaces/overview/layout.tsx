import { formatUtc, formatUtcFull, formatUtcTime } from "./present";

const number = new Intl.NumberFormat("en-GB");
export const formatCount = (value: number) => number.format(value);

/** A UTC time to the minute; its title gives the time to the second. */
export function Timestamp({ at }: { at: string }) {
  return (
    <time dateTime={at} title={formatUtcFull(at)}>
      {formatUtc(at)}
    </time>
  );
}

/** A UTC period to the minute, such as "16 Dec 21:00 to 23 Dec 21:00 UTC". */
export function Period({ from, to }: { from: string; to: string }) {
  return (
    <>
      <time dateTime={from} title={formatUtcFull(from)}>
        {formatUtcTime(from)}
      </time>{" "}
      to <Timestamp at={to} />
    </>
  );
}
