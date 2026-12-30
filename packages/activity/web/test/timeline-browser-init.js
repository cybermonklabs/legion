const overviewRequests = [];
Object.defineProperty(window, "overviewRequests", { value: overviewRequests });
const firstOverview = Promise.withResolvers();
const overviewGateKey = "activity-fixture-overview-released";
window.releaseFixtureOverview = () => {
  sessionStorage.setItem(overviewGateKey, "1");
  firstOverview.resolve();
};
const send = window.fetch;
window.fetch = (input, options) => {
  const url = new URL(input instanceof Request ? input.url : input, location.href);
  if (url.pathname === "/api/timeline/markers" && window.denyNextFixtureMarker) {
    window.denyNextFixtureMarker = false;
    const denied = Promise.withResolvers();
    window.releaseFixtureMarker = () =>
      denied.resolve(
        Response.json(
          { error: { code: "access_denied", message: "Current access could not be verified." } },
          { status: 403 }
        )
      );
    return denied.promise;
  }
  const response = send(input, options);
  if (url.pathname === "/api/timeline") {
    overviewRequests.push(url.search);
    if (overviewRequests.length === 1 && sessionStorage.getItem(overviewGateKey) === null)
      return firstOverview.promise.then(() => response);
  }
  return response;
};
