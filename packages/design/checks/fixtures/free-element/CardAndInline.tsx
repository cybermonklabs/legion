import type { ReactElement, ReactNode } from "react";

interface CardProps {
  extraRow: ReactElement;
}

export function Card({ extraRow }: CardProps) {
  return (
    <article>
      <h2>Card title</h2>
      <div>{extraRow}</div>
    </article>
  );
}

interface InlineProps {
  badge: ReactNode;
}

export function Inline({ badge }: InlineProps) {
  return <span>Waiting for {badge}</span>;
}
