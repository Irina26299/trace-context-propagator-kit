package trace_context_propagator_kit

import (
	"errors"
	"net/http"
	"strings"
	"testing"
)

const (
	validTraceID = "4bf92f3577b34da6a3ce929d0e0e4736"
	validSpanID  = "00f067aa0ba902b7"
)

func TestInjectWritesCanonicalHeader(t *testing.T) {
	p := New()
	h := http.Header{}
	sc := SpanContext{TraceID: validTraceID, SpanID: validSpanID, TraceFlags: 0x01}
	if err := p.Inject(h, sc); err != nil {
		t.Fatalf("Inject: %v", err)
	}
	want := "00-" + validTraceID + "-" + validSpanID + "-01"
	if got := h.Get(TraceParentHeader); got != want {
		t.Fatalf("traceparent = %q, want %q", got, want)
	}
	if _, ok := h[TraceStateHeader]; ok {
		t.Fatalf("tracestate should be absent when empty")
	}
}

func TestInjectClearsStaleTraceState(t *testing.T) {
	// A reused http.Header must not leak a previous request's tracestate.
	p := New()
	h := http.Header{}
	h.Set(TraceStateHeader, "vendor=old")
	sc := SpanContext{TraceID: validTraceID, SpanID: validSpanID}
	if err := p.Inject(h, sc); err != nil {
		t.Fatalf("Inject: %v", err)
	}
	if got := h.Get(TraceStateHeader); got != "" {
		t.Fatalf("tracestate = %q, want empty", got)
	}
}

func TestInjectRejectsBadIDs(t *testing.T) {
	p := New()
	cases := []struct {
		name string
		sc   SpanContext
		want error
	}{
		{"empty trace id", SpanContext{SpanID: validSpanID}, ErrInvalidTraceID},
		{"short trace id", SpanContext{TraceID: validTraceID[:31], SpanID: validSpanID}, ErrInvalidTraceID},
		{"uppercase trace id", SpanContext{TraceID: strings.ToUpper(validTraceID), SpanID: validSpanID}, ErrInvalidTraceID},
		{"all-zero trace id", SpanContext{TraceID: strings.Repeat("0", 32), SpanID: validSpanID}, ErrInvalidTraceID},
		{"empty span id", SpanContext{TraceID: validTraceID}, ErrInvalidSpanID},
		{"all-zero span id", SpanContext{TraceID: validTraceID, SpanID: strings.Repeat("0", 16)}, ErrInvalidSpanID},
		{"non-hex span id", SpanContext{TraceID: validTraceID, SpanID: "zzzzzzzzzzzzzzzz"}, ErrInvalidSpanID},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := p.Inject(http.Header{}, tc.sc)
			if !errors.Is(err, tc.want) {
				t.Fatalf("Inject error = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestInjectNilHeader(t *testing.T) {
	p := New()
	if err := p.Inject(nil, SpanContext{TraceID: validTraceID, SpanID: validSpanID}); err == nil {
		t.Fatal("Inject(nil) should fail")
	}
}

func TestExtractRoundTrip(t *testing.T) {
	p := New()
	h := http.Header{}
	h.Set(TraceParentHeader, "00-"+validTraceID+"-"+validSpanID+"-01")
	h.Set(TraceStateHeader, "vendor=abc,other=def")
	sc, err := p.Extract(h)
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	if sc.TraceID != validTraceID {
		t.Errorf("TraceID = %q", sc.TraceID)
	}
	if sc.SpanID != validSpanID {
		t.Errorf("SpanID = %q", sc.SpanID)
	}
	if sc.TraceFlags != 0x01 {
		t.Errorf("TraceFlags = %#x", sc.TraceFlags)
	}
	if sc.TraceState != "vendor=abc,other=def" {
		t.Errorf("TraceState = %q", sc.TraceState)
	}
	if !sc.Remote {
		t.Error("Remote should be true after Extract")
	}
	if !sc.Sampled() {
		t.Error("Sampled should be true for flags 01")
	}
}

func TestExtractMissingHeader(t *testing.T) {
	p := New()
	if _, err := p.Extract(http.Header{}); !errors.Is(err, ErrNoTraceParent) {
		t.Fatalf("err = %v, want ErrNoTraceParent", err)
	}
	if _, err := p.Extract(nil); !errors.Is(err, ErrNoTraceParent) {
		t.Fatalf("err = %v, want ErrNoTraceParent", err)
	}
}

func TestExtractRejectsMalformedTraceParent(t *testing.T) {
	p := New()
	cases := []struct {
		name string
		val  string
	}{
		{"too few fields", "00-" + validTraceID + "-" + validSpanID},
		{"too many fields", "00-" + validTraceID + "-" + validSpanID + "-01-extra"},
		{"bad version", "zz-" + validTraceID + "-" + validSpanID + "-01"},
		{"unsupported version", "01-" + validTraceID + "-" + validSpanID + "-01"},
		{"uppercase trace id", "00-" + strings.ToUpper(validTraceID) + "-" + validSpanID + "-01"},
		{"short flags", "00-" + validTraceID + "-" + validSpanID + "-1"},
		{"non-hex flags", "00-" + validTraceID + "-" + validSpanID + "-zz"},
		{"all-zero trace id", "00-" + strings.Repeat("0", 32) + "-" + validSpanID + "-01"},
		{"all-zero span id", "00-" + validTraceID + "-" + strings.Repeat("0", 16) + "-01"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := http.Header{}
			h.Set(TraceParentHeader, tc.val)
			if _, err := p.Extract(h); err == nil {
				t.Fatalf("Extract(%q) should fail", tc.val)
			}
		})
	}
}

func TestExtractAcceptsFutureVersionWithPrefixF(t *testing.T) {
	// The spec says a version starting with "f" must be parsed as if it were
	// version 00, so receivers can interoperate with a future version that
	// only adds trailing fields. We do not read those trailing fields, but we
	// must not reject the header outright.
	p := New()
	h := http.Header{}
	h.Set(TraceParentHeader, "f0-"+validTraceID+"-"+validSpanID+"-01")
	sc, err := p.Extract(h)
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	if sc.TraceID != validTraceID || sc.SpanID != validSpanID {
		t.Fatalf("unexpected context: %+v", sc)
	}
}

func TestExtractRejectsBadTraceState(t *testing.T) {
	p := New()
	cases := []string{
		"leading comma",
		",vendor=abc",
		"trailing comma",
		"vendor=abc,",
		"empty member",
		"vendor=abc,,other=def",
		"whitespace",
		"vendor =abc",
		"missing equals",
		"vendorabc",
		"empty key",
		"=abc",
	}
	for _, tc := range cases {
		t.Run(tc, func(t *testing.T) {
			h := http.Header{}
			h.Set(TraceParentHeader, "00-"+validTraceID+"-"+validSpanID+"-01")
			h.Set(TraceStateHeader, tc)
			if _, err := p.Extract(h); !errors.Is(err, ErrInvalidTraceState) {
				t.Fatalf("Extract err = %v, want ErrInvalidTraceState", err)
			}
		})
	}
}

func TestParseAndFormatTraceParentRoundTrip(t *testing.T) {
	raw := "00-" + validTraceID + "-" + validSpanID + "-01"
	sc, err := ParseTraceParent(raw)
	if err != nil {
		t.Fatalf("ParseTraceParent: %v", err)
	}
	if !sc.Remote {
		t.Error("ParseTraceParent should mark the context Remote")
	}
	got, err := FormatTraceParent(sc)
	if err != nil {
		t.Fatalf("FormatTraceParent: %v", err)
	}
	if got != raw {
		t.Fatalf("round trip = %q, want %q", got, raw)
	}
}

func TestParseTraceParentEmpty(t *testing.T) {
	if _, err := ParseTraceParent(""); !errors.Is(err, ErrNoTraceParent) {
		t.Fatalf("err = %v, want ErrNoTraceParent", err)
	}
}

func TestFormatTraceParentRejectsBadIDs(t *testing.T) {
	if _, err := FormatTraceParent(SpanContext{TraceID: "nope", SpanID: validSpanID}); !errors.Is(err, ErrInvalidTraceID) {
		t.Fatalf("err = %v, want ErrInvalidTraceID", err)
	}
	if _, err := FormatTraceParent(SpanContext{TraceID: validTraceID, SpanID: "nope"}); !errors.Is(err, ErrInvalidSpanID) {
		t.Fatalf("err = %v, want ErrInvalidSpanID", err)
	}
}

func TestSampledFlag(t *testing.T) {
	if (SpanContext{TraceFlags: 0x00}).Sampled() {
		t.Error("flags 00 should not be sampled")
	}
	if !(SpanContext{TraceFlags: 0x01}).Sampled() {
		t.Error("flags 01 should be sampled")
	}
	// Bit 1 is reserved by the spec and must not affect sampling.
	if (SpanContext{TraceFlags: 0x02}).Sampled() {
		t.Error("flags 02 should not be sampled")
	}
}
