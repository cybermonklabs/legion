import { Button } from "@legion/design/ui";
import { useState } from "react";

export const title = "Inline actions";

export function Page() {
  const [presses, setPresses] = useState(0);
  const press = () => setPresses((count) => count + 1);
  return (
    <div className="flex flex-col gap-6">
      <h1 className="text-xl font-semibold">Inline actions</h1>
      <p role="status">Presses: {presses}</p>
      <div className="flex flex-wrap items-center gap-4 text-sm">
        <div data-inline-example="show-more">
          <Button onClick={press} presentation="show-more" variant="inline">
            <span>
              Show more (<span>25</span> left)
            </span>
          </Button>
        </div>
        <div data-inline-example="retry-app">
          <Button onClick={press} presentation="retry" surface="app" variant="inline">
            Retry
          </Button>
        </div>
        <div data-inline-example="retry-page">
          <Button onClick={press} presentation="retry" surface="page" variant="inline">
            Retry
          </Button>
        </div>
        <div data-inline-example="pending">
          <Button onClick={press} pending presentation="show-more" variant="inline">
            <span>Show more</span>
          </Button>
        </div>
        <div data-inline-example="refused">
          <Button
            onClick={press}
            presentation="retry"
            refused="References are unavailable"
            surface="app"
            variant="inline"
          >
            Retry
          </Button>
        </div>
      </div>
    </div>
  );
}
