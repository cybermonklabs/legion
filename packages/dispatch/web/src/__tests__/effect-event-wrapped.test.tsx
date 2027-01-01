import { expect, test } from "bun:test";
import { render } from "@testing-library/react";
import { forwardRef, type JSXElementConstructor, memo, useEffect, useEffectEvent } from "react";

interface ReaderProps {
  readonly value: string;
  readonly turn: number;
  readonly onSeen: (seen: string) => void;
}

function useSeenOnTurn({ value, turn, onSeen }: ReaderProps): void {
  const read = useEffectEvent(() => value);
  useEffect(() => {
    onSeen(`${turn}:${read()}`);
  }, [turn, onSeen]);
}

function PlainReader(props: ReaderProps) {
  useSeenOnTurn(props);
  return null;
}

const MemoReader = memo(function MemoReader(props: ReaderProps) {
  useSeenOnTurn(props);
  return null;
});

const ForwardRefReader = forwardRef<HTMLSpanElement, ReaderProps>(
  function ForwardRefReader(props, ref) {
    useSeenOnTurn(props);
    return <span ref={ref} />;
  }
);

function seenOnTheSecondTurn(Reader: JSXElementConstructor<ReaderProps>): string | undefined {
  const seen: string[] = [];
  const onSeen = (reading: string) => {
    seen.push(reading);
  };
  const { rerender, unmount } = render(<Reader value="first" turn={1} onSeen={onSeen} />);
  rerender(<Reader value="second" turn={2} onSeen={onSeen} />);
  unmount();
  return seen.at(-1);
}

test("an effect event in a plain component reads the newest value when its effect runs again", () => {
  expect(seenOnTheSecondTurn(PlainReader)).toBe("2:second");
});

test("an effect event in a memo() component reads the newest value when its effect runs again", () => {
  expect(seenOnTheSecondTurn(MemoReader)).toBe("2:second");
});

test("an effect event in a forwardRef() component reads the newest value when its effect runs again", () => {
  expect(seenOnTheSecondTurn(ForwardRefReader)).toBe("2:second");
});
