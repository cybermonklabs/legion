package auditexport

import "time"

// SetGCSRequestTimeoutForTest shortens one client's requests without changing other tests.
func SetGCSRequestTimeoutForTest(client *GCS, timeout time.Duration) {
	client.requestTimeout = timeout
}
