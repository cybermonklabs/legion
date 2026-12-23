import { test } from "bun:test";
import { render } from "@testing-library/react";
import { Suspense, use } from "react";

const pending = new Promise<string>(() => {});

function ReadsPendingText() {
  return <p>{use(pending)}</p>;
}

test("a component that suspends inside an act nothing awaits fails its row", async () => {
  render(
    <Suspense fallback={<p>loading</p>}>
      <ReadsPendingText />
    </Suspense>
  );
  await Bun.sleep(0);
});
