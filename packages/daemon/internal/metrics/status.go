package metrics

import "strconv"

const (
	HTTPSuccess     HTTPStatus = "2xx"
	HTTPRedirect    HTTPStatus = "3xx"
	HTTPClientError HTTPStatus = "4xx"
	HTTPServerError HTTPStatus = "5xx"
	HTTPOther       HTTPStatus = "other"
)

// HTTPStatusOf groups API responses by HTTP status class.
func HTTPStatusOf(code int) HTTPStatus {
	switch code / 100 {
	case 2:
		return HTTPSuccess
	case 3:
		return HTTPRedirect
	case 4:
		return HTTPClientError
	case 5:
		return HTTPServerError
	default:
		return HTTPOther
	}
}

func kubeStatus(code int) string {
	switch code {
	case 0:
		return "error"
	case 200, 201, 204, 409, 500:
		return strconv.Itoa(code)
	default:
		return "other"
	}
}

func githubStatus(code int) string {
	switch code {
	case 0:
		return "error"
	case 200, 201, 304, 403, 429:
		return strconv.Itoa(code)
	default:
		return "other"
	}
}
