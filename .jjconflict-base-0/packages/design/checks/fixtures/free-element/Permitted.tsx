import type { ReactNode } from "react";

interface ReactElement {
  label: string;
}

type Message = string;

interface MessageProps {
  children?: ReactNode;
  entry: ReactElement;
  format: (label: string) => Message;
  onChange: (label: string) => void;
  canChange: () => boolean;
  rootRef: (element: HTMLDivElement | null) => void | (() => void);
}

export function Message({ children, entry, format, rootRef }: MessageProps) {
  return (
    <div ref={rootRef}>
      {format(entry.label)}
      {children}
    </div>
  );
}

interface ContentProps {
  children: (label: string) => ReactNode;
}

export function Content({ children }: ContentProps) {
  return <div>{children("Current")}</div>;
}

export interface StoredContent {
  preview: ReactNode;
  draw(): ReactNode;
}

export function readContent({ preview, draw }: StoredContent) {
  return <div>{preview ?? draw()}</div>;
}

export function ReadContent({ preview }: StoredContent) {
  return { preview };
}
