import type { ReactNode } from "react";

export function Dot(): ReactNode {
  return (
    <span aria-hidden="true" className="shrink-0">
      ·
    </span>
  );
}

export function KindBullet({
  colour,
  mark,
}: {
  colour: string;
  mark: "data-ask-bullet" | "data-decision-bullet";
}): ReactNode {
  return (
    <span
      aria-hidden="true"
      className="flex h-6 w-[18px] shrink-0 items-center justify-center"
      {...{ [mark]: "" }}
    >
      <i className={`block size-[7px] rounded-full ${colour}`} />
    </span>
  );
}
