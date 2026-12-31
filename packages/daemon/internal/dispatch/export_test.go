package dispatch

func ObserveWire(c *HTTPClient, encode func(any) ([]byte, error), decode func([]byte, any) error) {
	c.encode, c.decode = encode, decode
}
