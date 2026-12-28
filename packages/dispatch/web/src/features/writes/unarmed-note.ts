// @ts-nocheck
export function noteUnarmed(where, label) {
  const named = (element) =>
    element instanceof Element
      ? `${element.tagName.toLowerCase()}[${(element.getAttribute("aria-label") ?? element.getAttribute("title") ?? element.textContent ?? "").trim().replace(/\s+/g, " ").slice(0, 60)}]`
      : "none";
  const stack = (new Error().stack ?? "").split("\n").filter((line) => line.includes("/web/src/"));
  const short = (line) => line.replace(/^\s*at\s+/, "").replace(/\(?\S*\/web\/src\//, "").replace(/:\d+\)?$/, "").trim();
  const code = stack.filter((line) => !/unarmed-note|__tests__|\.test\.|-fixture|useKeyedWrite\.ts|write-store\.ts/.test(line)).slice(0, 3).map(short);
  const test = stack.filter((line) => /\.test\.tsx?:/.test(line)).slice(-1).map(short);
  const pressed = globalThis.window?.event?.target;
  process.stderr.write(
    `\nUNARMED\t${where}\t${label}\t${globalThis.window?.event?.type ?? "-"}:${named(pressed)}\t${named(document.activeElement)}\t${code.join(" < ") || "-"}\t${test[0] ?? "-"}\t${Bun.main ?? ""}\n`
  );
}
