package metrics

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/weaztoven/loadbear/internal/backend"
)

func TestEscapeLabel(t *testing.T) {
	const value = "backend\"\\\nname"
	const want = `backend\"\\\nname`
	if got := escapeLabel(value); got != want {
		t.Fatalf("escaped label = %q, want %q", got, want)
	}
}

func TestTunnelMetricBackendLabelIsEscaped(t *testing.T) {
	b, err := backend.New("http://127.0.0.1:8081", 1)
	if err != nil {
		t.Fatal(err)
	}
	b.URL.RawQuery = "q=quote\"\\\n"
	collector := New([]*backend.Backend{b})
	collector.RecordTunnelOpened(b)
	collector.RecordTunnelClosed(b, TunnelReasonUpstreamError, 2*time.Second)
	text := collector.PrometheusText()
	sum := sha256.Sum256([]byte(b.URL.String()))
	label := fmt.Sprintf("backend-%x", sum[:6])
	want := fmt.Sprintf(`loadbear_backend_active_tunnels{backend="%s"} 0`, label)
	if !strings.Contains(text, want) {
		t.Fatalf("escaped backend label missing %q:\n%s", want, text)
	}
	want = fmt.Sprintf(`loadbear_tunnel_closed_total{backend="%s",reason="upstream_error"} 1`, label)
	if !strings.Contains(text, want) {
		t.Fatalf("escaped tunnel label missing %q:\n%s", want, text)
	}
}
