package leakguardtest

const GhReadNotFound = "HTTP/2.0 404 Not Found\n" + ghReadHeaders +
	`{"message":"Not Found","documentation_url":"https://docs.github.com/rest/repos/repos#get-a-repository","status":"404"}` +
	"gh: Not Found (HTTP 404)\n"

const GhReadServerError = "HTTP/2.0 500 Internal Server Error\n" + ghReadHeaders +
	`{"message":"Server Error"}` +
	GhReadServerErrorLine

const GhReadServerErrorLine = "gh: Server Error (HTTP 500)\n"

const ghReadHeaders = "Access-Control-Allow-Origin: *\r\n" +
	"Access-Control-Expose-Headers: ETag, Link, Location, Retry-After, X-GitHub-OTP, X-RateLimit-Limit, X-RateLimit-Remaining, " +
	"X-RateLimit-Used, X-RateLimit-Resource, X-RateLimit-Reset, X-OAuth-Scopes, X-Accepted-OAuth-Scopes, X-Poll-Interval, " +
	"X-GitHub-Media-Type, X-GitHub-SSO, X-GitHub-Request-Id, Deprecation, Sunset, Warning\r\n" +
	"Content-Security-Policy: default-src 'none'\r\n" +
	"Content-Type: application/json; charset=utf-8\r\n" +
	"Date: Thu, 19 Nov 2026 22:13:36 GMT\r\n" +
	"Referrer-Policy: origin-when-cross-origin, strict-origin-when-cross-origin\r\n" +
	"Server: github.com\r\n" +
	"Strict-Transport-Security: max-age=31536000; includeSubdomains; preload\r\n" +
	"Vary: Accept-Encoding, Accept, X-Requested-With\r\n" +
	"X-Accepted-Github-Permissions: metadata=read\r\n" +
	"X-Content-Type-Options: nosniff\r\n" +
	"X-Frame-Options: deny\r\n" +
	"X-Github-Api-Version-Selected: 2022-11-28\r\n" +
	"X-Github-Edge-Region: westus2\r\n" +
	"X-Github-Media-Type: github.v3; format=json\r\n" +
	"X-Github-Request-Id: F206:11682F:23BE0F:379CCB:6AFF748F\r\n" +
	"X-Ratelimit-Limit: 15000\r\n" +
	"X-Ratelimit-Remaining: 14896\r\n" +
	"X-Ratelimit-Reset: 1795126699\r\n" +
	"X-Ratelimit-Resource: core\r\n" +
	"X-Ratelimit-Used: 104\r\n" +
	"X-Xss-Protection: 0\r\n" +
	"\r\n"
