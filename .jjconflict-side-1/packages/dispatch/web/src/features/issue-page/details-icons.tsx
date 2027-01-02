import type { ReactNode } from "react";

function icon(shape: ReactNode): ReactNode {
  return (
    <svg
      aria-hidden="true"
      className="inline-block size-3 align-[-1px]"
      fill="none"
      stroke="currentColor"
      strokeLinecap="round"
      strokeLinejoin="round"
      strokeWidth="1.2"
      viewBox="0 0 12 12"
    >
      {shape}
    </svg>
  );
}

export const UPRIGHT_BAR = icon(
  <rect fill="currentColor" height="9" stroke="none" width="5" x="3.5" y="1.5" />
);

export const CIRCLED_DOT = icon(
  <>
    <circle cx="6" cy="6" r="4.4" />
    <circle cx="6" cy="6" fill="currentColor" r="1.5" stroke="none" />
  </>
);

export const SLASHED_CIRCLE = icon(
  <>
    <circle cx="6" cy="6" r="4.4" />
    <path d="M2.9 9.1l6.2-6.2" />
  </>
);

export const HOUSE = icon(<path d="M2 10.4V5.6L6 1.8l4 3.8v4.8z" />);

export const CALENDAR_PAGE = icon(
  <>
    <rect height="8" width="9" x="1.5" y="2.5" />
    <path d="M1.5 5.3h9M4 1.3v2.4M8 1.3v2.4" />
  </>
);

export const FLAG = icon(
  <>
    <path d="M2.8 10.6V1.6" />
    <path d="M2.8 1.9h6.6L7.7 4.5l1.7 2.6H2.8z" fill="currentColor" />
  </>
);

export const RIGHT_OVER_LEFT_ARROWS = icon(
  <path d="M2 4.2h8M7.8 2l2.2 2.2-2.2 2.2M10 7.8H2M4.2 5.6 2 7.8l2.2 2.2" />
);

export const GRID_SQUARE = icon(
  <>
    <rect height="8.4" width="8.4" x="1.8" y="1.8" />
    <path d="M4.6 1.8v8.4M7.4 1.8v8.4M1.8 4.6h8.4M1.8 7.4h8.4" strokeWidth="0.8" />
  </>
);

export const TICKED_BOX = icon(
  <>
    <rect height="8.4" width="8.4" x="1.8" y="1.8" />
    <path d="M3.9 6.1l1.5 1.5 2.8-3.2" />
  </>
);

export const SMILING_FACE = icon(
  <>
    <circle cx="6" cy="6" r="4.4" />
    <circle cx="4.5" cy="4.9" fill="currentColor" r="0.7" stroke="none" />
    <circle cx="7.5" cy="4.9" fill="currentColor" r="0.7" stroke="none" />
    <path d="M4 7.1a2.3 2.3 0 0 0 4 0" />
  </>
);

export const LINED_SQUARE = icon(
  <>
    <rect height="8.4" width="8.4" x="1.8" y="1.8" />
    <path d="M1.8 4.6h8.4M1.8 7.4h8.4" strokeWidth="0.8" />
  </>
);

export const SQUARE_IN_SQUARE = icon(
  <>
    <rect height="8.4" width="8.4" x="1.8" y="1.8" />
    <rect fill="currentColor" height="3.6" stroke="none" width="3.6" x="4.2" y="4.2" />
  </>
);
