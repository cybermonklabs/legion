const activityReadPaths = [];
Object.defineProperty(window, "activityReadPaths", { value: activityReadPaths });
const send = window.fetch;
window.fetch = (input, options) => {
  const url = new URL(input instanceof Request ? input.url : input, location.href);
  activityReadPaths.push(url.pathname);
  return send(input, options);
};
