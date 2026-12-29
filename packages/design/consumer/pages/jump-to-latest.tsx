import { JumpToLatest } from "@legion/design/ui";
import { useRef, useState } from "react";

export const title = "Jump to latest";

const LINES = Array.from({ length: 60 }, (_, index) => `Line ${index + 1} of the shared build log`);

export function Page() {
  const box = useRef<HTMLElement>(null);
  const [atEnd, setAtEnd] = useState(false);
  return (
    <div className="flex flex-col gap-6">
      <h1 className="text-xl font-semibold">Jump to latest</h1>
      <div className="relative">
        <section
          aria-label="Build log"
          className="h-96 overflow-y-auto border border-border p-4 text-sm"
          onScroll={({ currentTarget: { clientHeight, scrollHeight, scrollTop } }) =>
            setAtEnd(scrollHeight - scrollTop - clientHeight < 1)
          }
          ref={box}
          // biome-ignore lint/a11y/noNoninteractiveTabindex: a box that scrolls takes the keyboard
          tabIndex={0}
        >
          {LINES.map((line) => (
            <p key={line}>{line}</p>
          ))}
        </section>
        {atEnd ? null : (
          <JumpToLatest
            className="absolute bottom-3 left-1/2 -translate-x-1/2"
            newCount={3}
            onClick={() => box.current?.scrollTo(0, box.current.scrollHeight)}
          />
        )}
      </div>
    </div>
  );
}
