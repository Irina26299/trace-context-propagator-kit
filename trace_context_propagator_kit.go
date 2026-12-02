// Package trace_context_propagator_kit implements the W3C Trace Context
// propagation format for HTTP headers as described by the Trace Context
// Recommendation (https://www.w3.org/TR/trace-context/).
//
// The package deliberately keeps the surface area small: a Propagator can
// inject a SpanContext into an http.Header and extract one back out. The
// inject/extract split matches the way HTTP clients and servers are written
// in Go, and it avoids tying the package to any particular tracing backend.
package trace_context_propagator_kit

import (
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
)

const (
	// TraceParentHeader is the canonical W3C header name.
	TraceParentHeader = "traceparent"
	// TraceStateHeader is the optional vendor-specific header.
	TraceStateHeader = "tracestate"

	traceParentVersion = "00"
)

// Errors returned by Extract. They are sentinel values so callers can use
// errors.Is without depending on the exact wording.
var (
	ErrNoTraceParent  = errors.New("trace-context: no traceparent header")
	ErrInvalidTraceParent = errors.New("trace-context: invalid traceparent header")
	ErrInvalidTraceID  = errors.New("trace-context: trace-id must be 32 lowercase hex characters and not all zero")
	ErrInvalidSpanID   = errors.New("trace-context: span-id must be 16 lowercase hex characters and not all zero")
	ErrInvalidFlags    = errors.New("trace-context: trace-flags must be 2 lowercase hex characters")
	ErrInvalidTraceState = errors.New("trace-context: malformed tracestate")
)

// SpanContext is the subset of a span's identity that crosses process
// boundaries. TraceID and SpanID are stored as their canonical lowercase hex
// strings rather than byte slices so that comparison and serialisation are
// allocation-free and cannot drift from the wire format.
type SpanContext struct {
	TraceID    string
	SpanID     string
	TraceFlags byte
	TraceState string
	// Remote records whether the context came from Extract. It is informational
	// only; the propagator never uses it to make decisions.
	Remote bool
}

// Propagator injects and extracts W3C Trace Context headers. The zero value is
// ready to use.
type Propagator struct{}

// New returns a Propagator. It exists so callers can hold a value that reads
// naturally, e.g. `prop := tracecontext.New()`, without having to reason about
// a zero struct.
func New() *Propagator { return &Propagator{} }

// Inject writes the traceparent header for sc into h. If sc.TraceState is
// non-empty it is written to the tracestate header as well.
//
// Inject returns an error when sc cannot be represented on the wire: a
// traceparent header is the only mandatory field, so an empty or malformed
// TraceID/SpanID is a programming error rather than something the peer can
// recover from.
func (p *Propagator) Inject(h http.Header, sc SpanContext) error {
	if h == nil {
		return errors.New("trace-context: nil http.Header")
	}
	if err := validateTraceID(sc.TraceID); err != nil {
		return err
	}
	if err := validateSpanID(sc.SpanID); err != nil {
		return err
	}
	// TraceFlags is a byte, so any value is representable in two hex digits.
	// We still normalise to lowercase for the wire.

	var b strings.Builder
	b.Grow(55) // 2 + 1 + 32 + 1 + 16 + 1 + 2
	b.WriteString(traceParentVersion)
	b.WriteByte('-')
	b.WriteString(sc.TraceID)
	b.WriteByte('-')
	b.WriteString(sc.SpanID)
	b.WriteByte('-')
	writeHexByte(&b, sc.TraceFlags)

	h.Set(TraceParentHeader, b.String())
	if sc.TraceState != "" {
		h.Set(TraceStateHeader, sc.TraceState)
	} else {
		h.Del(TraceStateHeader)
	}
	return nil
}

// Extract reads the traceparent header from h and returns the SpanContext it
// describes. If the tracestate header is present and well-formed it is
// attached to the result; a malformed tracestate is reported as
// ErrInvalidTraceState rather than silently dropped, because dropping it would
// hide a real interoperability problem.
//
// The returned SpanContext always has Remote set to true.
func (p *Propagator) Extract(h http.Header) (SpanContext, error) {
	if h == nil {
		return SpanContext{}, ErrNoTraceParent
	}
	raw := h.Get(TraceParentHeader)
	if raw == "" {
		return SpanContext{}, ErrNoTraceParent
	}

	sc, err := parseTraceParent(raw)
	if err != nil {
		return SpanContext{}, err
	}

	if ts := h.Get(TraceStateHeader); ts != "" {
		if err := validateTraceState(ts); err != nil {
			return SpanContext{}, err
		}
		sc.TraceState = ts
	}

	sc.Remote = true
	return sc, nil
}

// parseTraceParent decodes a traceparent header value. The grammar is:
//
//	version "-" trace-id "-" span-id "-" trace-flags
//
// We accept version 00 and any future version whose first byte is "f".
// Everything else is rejected: the spec requires recipients to ignore
// unknown versions rather than guess, and guessing is how you end up
// forwarding a span that is not actually a child of the one you think.
func parseTraceParent(raw string) (SpanContext, error) {
	parts := strings.Split(raw, "-")
	if len(parts) != 4 {
		return SpanContext{}, fmt.Errorf("%w: expected 4 fields, got %d", ErrInvalidTraceParent, len(parts))
	}

	version := parts[0]
	if len(version) != 2 {
		return SpanContext{}, fmt.Errorf("%w: version must be 2 hex characters", ErrInvalidTraceParent)
	}
	if _, err := hex.DecodeString(version); err != nil {
		return SpanContext{}, fmt.Errorf("%w: version is not hex", ErrInvalidTraceParent)
	}
	if version != traceParentVersion && !strings.HasPrefix(version, "f") {
		return SpanContext{}, fmt.Errorf("%w: unsupported version %q", ErrInvalidTraceParent, version)
	}

	traceID := parts[1]
	if err := validateTraceID(traceID); err != nil {
		return SpanContext{}, err
	}

	spanID := parts[2]
	if err := validateSpanID(spanID); err != nil {
		return SpanContext{}, err
	}

	flags := parts[3]
	if len(flags) != 2 {
		return SpanContext{}, ErrInvalidFlags
	}
	b, err := hex.DecodeString(flags)
	if err != nil {
		return SpanContext{}, ErrInvalidFlags
	}

	return SpanContext{
		TraceID:    traceID,
		SpanID:     spanID,
		TraceFlags: b[0],
	}, nil
}

func validateTraceID(s string) error {
	if len(s) != 32 {
		return ErrInvalidTraceID
	}
	if s == strings.Repeat("0", 32) {
		return ErrInvalidTraceID
	}
	if !isLowerHex(s) {
		return ErrInvalidTraceID
	}
	return nil
}

func validateSpanID(s string) error {
	if len(s) != 16 {
		return ErrInvalidSpanID
	}
	if s == strings.Repeat("0", 16) {
		return ErrInvalidSpanID
	}
	if !isLowerHex(s) {
		return ErrInvalidSpanID
	}
	return nil
}

// isLowerHex reports whether every byte of s is a lowercase hex digit. The
// spec mandates lowercase, and being strict here means a peer that sends
// uppercase gets a clear error instead of a context that compares unequal to
// the same context produced locally.
func isLowerHex(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') {
			continue
		}
		return false
	}
	return true
}

func writeHexByte(b *strings.Builder, v byte) {
	const digits = "0123456789abcdef"
	b.WriteByte(digits[v>>4])
	b.WriteByte(digits[v&0x0f])
}

// validateTraceState checks the tracestate header against the subset of the
// grammar we are willing to forward. We deliberately do not attempt to parse
// the list into key/value pairs: the header is opaque to the propagator, and
// the only thing that matters for correctness is that we do not corrupt it.
//
// The rules enforced here are the ones a receiver can check without knowing
// the vendors named in the header:
//   - the value is non-empty and has no leading or trailing comma
//   - no empty list members
//   - no whitespace inside a member
//   - at least one "=" per member, with a non-empty key
func validateTraceState(s string) error {
	if s == "" {
		return ErrInvalidTraceState
	}
	if strings.HasPrefix(s, ",") || strings.HasSuffix(s, ",") {
		return ErrInvalidTraceState
	}
	members := strings.Split(s, ",")
	for _, m := range members {
		if m == "" {
			return ErrInvalidTraceState
		}
		if strings.ContainsAny(m, " \t\r\n") {
			return ErrInvalidTraceState
		}
		eq := strings.IndexByte(m, '=')
		if eq <= 0 {
			return ErrInvalidTraceState
		}
		key := m[:eq]
		if !isValidTraceStateKey(key) {
			return ErrInvalidTraceState
		}
	}
	return nil
}

// isValidTraceStateKey accepts the subset of the tracestate key grammar that
// we can validate without a full parser: a tenant part optionally followed by
// "@" and a system part, both made of lowercase alphanumerics and a few
// punctuation characters.
func isValidTraceStateKey(k string) bool {
	if k == "" {
		return false
	}
	at := strings.IndexByte(k, '@')
	if at == -1 {
		return isTraceStateToken(k)
	}
	if at == 0 || at == len(k)-1 {
		return false
	}
	if strings.IndexByte(k[at+1:], '@') != -1 {
		return false
	}
	return isTraceStateToken(k[:at]) && isTraceStateToken(k[at+1:])
}

func isTraceStateToken(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z':
		case c >= '0' && c <= '9':
		case c == '_' || c == '-' || c == '*' || c == '/':
		default:
			return false
		}
	}
	return len(s) > 0
}

// ParseTraceParent is a convenience wrapper around Extract for callers that
// already have the header value as a string. It is exported because the
// header value is frequently obtained from a non-http.Header source (a
// message envelope, a log line, a test fixture).
func ParseTraceParent(raw string) (SpanContext, error) {
	if raw == "" {
		return SpanContext{}, ErrNoTraceParent
	}
	sc, err := parseTraceParent(raw)
	if err != nil {
		return SpanContext{}, err
	}
	sc.Remote = true
	return sc, nil
}

// FormatTraceParent returns the canonical traceparent header value for sc. It
// is the inverse of ParseTraceParent and is exported so callers can build a
// header value without constructing an http.Header first.
func FormatTraceParent(sc SpanContext) (string, error) {
	if err := validateTraceID(sc.TraceID); err != nil {
		return "", err
	}
	if err := validateSpanID(sc.SpanID); err != nil {
		return "", err
	}
	var b strings.Builder
	b.Grow(55)
	b.WriteString(traceParentVersion)
	b.WriteByte('-')
	b.WriteString(sc.TraceID)
	b.WriteByte('-')
	b.WriteString(sc.SpanID)
	b.WriteByte('-')
	writeHexByte(&b, sc.TraceFlags)
	return b.String(), nil
}

// Sampled reports whether the sampled flag (bit 0) is set. The method exists
// so callers do not have to remember which bit it is.
func (sc SpanContext) Sampled() bool { return sc.TraceFlags&0x01 != 0 }

// String renders the context for logs. It is not a wire format; use
// FormatTraceParent for that.
func (sc SpanContext) String() string {
	return "trace_id=" + sc.TraceID +
		" span_id=" + sc.SpanID +
		" flags=" + strconv.FormatUint(uint64(sc.TraceFlags), 16)
}
