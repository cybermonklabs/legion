// Package deliverywire names the headers of a GitHub delivery on the GITHUB_DELIVERIES stream, which
// the listener's ingest writes and every reader of the delivery log reads.
package deliverywire

const (
	HeaderDelivery       = "Github-Delivery"        // GitHub's X-GitHub-Delivery GUID
	HeaderEvent          = "Github-Event"           // GitHub's X-GitHub-Event
	HeaderHookID         = "Github-Hook-Id"         // GitHub's X-GitHub-Hook-ID
	HeaderTargetType     = "Github-Target-Type"     // GitHub's X-GitHub-Hook-Installation-Target-Type
	HeaderTargetID       = "Github-Target-Id"       // GitHub's X-GitHub-Hook-Installation-Target-ID
	HeaderInstallationID = "Github-Installation-Id" // the body's installation.id; empty where it names none
	HeaderReceivedAt     = "Github-Received-At"     // unix milliseconds of the listener's receipt
	HeaderBodyObject     = "Github-Body-Object"     // the object in the bodies bucket that holds a body too large for a message
	HeaderBodySHA256     = "Github-Body-Sha256"     // hex SHA-256 of the body as GitHub sent it
)

// SignedFields are the headers a delivery's signature covers, in the order it signs them; the
// signed data is the body as GitHub sent it, also when the message carries it in an object.
var SignedFields = [...]string{HeaderDelivery, HeaderEvent, HeaderInstallationID, HeaderBodyObject, HeaderBodySHA256}
