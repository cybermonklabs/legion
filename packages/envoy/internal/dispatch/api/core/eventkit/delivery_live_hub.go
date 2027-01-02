package eventkit

func Signal(wake chan struct{}) {
	select {
	case wake <- struct{}{}:
	default:
	}
}
