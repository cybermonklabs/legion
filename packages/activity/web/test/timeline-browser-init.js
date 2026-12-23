let now = Date.now();
Date.now = () => ++now;

const overviewRequests = [];
Object.defineProperty(window, "overviewRequests", { value: overviewRequests });
const send = window.fetch;
window.fetch = (input, options) => {
  const url = new URL(input instanceof Request ? input.url : input, location.href);
  if (url.pathname === "/api/timeline") overviewRequests.push(url.searchParams.get("to"));
  return send(input, options);
};
