import { LineChart, ScatterChart } from "echarts/charts";
import {
  AriaComponent,
  DataZoomInsideComponent,
  DataZoomSliderComponent,
  GridComponent,
  TooltipComponent,
} from "echarts/components";
import { format, getInstanceByDom, init, use } from "echarts/core";
import { CanvasRenderer } from "echarts/renderers";

/**
 * The one module through which the web app loads ECharts. `Timeline.tsx`, the Evals tab's merge
 * timeline, imports it dynamically, so its chunk holds ECharts' core and only the parts below,
 * never the charts, components and renderers the full `echarts` package registers that the
 * timeline does not draw (`web/scripts/today-chunks.ts`, rule 4, holds the ECharts chunks to
 * 600,000 bytes). Each part serves what `Timeline`'s `setOption` and its mount effect ask for:
 *
 * - `LineChart`: the one `line` series, the step line of the merges waiting to deploy.
 * - `ScatterChart`: the three `scatter` series, the deploys, the pipeline failures and the merges.
 * - `GridComponent`: the grid with its `value` x axis and its `time` y axis. It installs the
 *   cartesian coordinate system, an x and a y axis model of every axis type, the time scale
 *   among them, and the axis pointer.
 * - `DataZoomInsideComponent` and `DataZoomSliderComponent`: the `dataZoom` of type `inside`, which
 *   a plain wheel pans, and the one of type `slider`; either installs the `dataZoom` action the
 *   Ctrl+wheel zoom dispatches.
 * - `TooltipComponent`: the `tooltip` each point shows.
 * - `AriaComponent`: the `aria` description ECharts writes onto the chart's host.
 * - `CanvasRenderer`: `init` with `renderer: "canvas"`.
 *
 * `format` is ECharts' own, whose `encodeHTML` escapes each tooltip's text. `getInstanceByDom` is
 * what `e2e/delivery.e2e.ts` calls on this module's chunk to find the chart the page made.
 */
use([
  LineChart,
  ScatterChart,
  GridComponent,
  DataZoomInsideComponent,
  DataZoomSliderComponent,
  TooltipComponent,
  AriaComponent,
  CanvasRenderer,
]);

export { format, getInstanceByDom, init };
