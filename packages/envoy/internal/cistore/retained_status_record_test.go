package cistore_test

const retainedStatusRecord = `{"owner":"acme","repo":"widgets","number":"72","sha":"0000000000000000000000000000000000000072","checks":null,"suites":null,"statuses":{"ci/preview":{"context":"ci/preview","state":"success","created_at":"2026-12-01T09:00:00Z","url":"","description":"","observed_at":1796115900000}},"last_event_at":1796115900000,"generation":0,"emitted_count":0,"settled_emitted":false,"runs_whole":true,"schema":1}`

var retainedStatusHead = readerHead{"acme", "widgets", "72"}
