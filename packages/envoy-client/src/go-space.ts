import { goBlankPattern } from "@legion/contracts/go-blank";

const GO_SPACE = goSpaceClass();

function goSpaceClass(): string {
  const set = /^\^\[(.+)\]\*\$$/u.exec(goBlankPattern.source)?.[1];
  if (set === undefined) {
    throw new Error(
      `goBlankPattern (@legion/contracts/go-blank) is no longer one character class: ${goBlankPattern.source}`
    );
  }
  return set;
}

export const goSpaceAtEnds = new RegExp(`^[${GO_SPACE}]+|[${GO_SPACE}]+$`, "gu");
export const goSpaceAtEnd = new RegExp(`[${GO_SPACE}]+$`, "u");

export const pathNamesNothingPattern = new RegExp(`^[${GO_SPACE}]*[./]*[${GO_SPACE}]*$`, "u");
