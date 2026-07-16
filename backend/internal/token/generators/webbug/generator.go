// generator.go

package webbug

import (
	"bytes"
	"context"
	_ "embed"
	"net/http"
	"strings"

	"github.com/canary-token-generator/backend/internal/event"
	"github.com/canary-token-generator/backend/internal/middleware"
	"github.com/canary-token-generator/backend/internal/token"
	"github.com/canary-token-generator/backend/internal/token/generators"
)

const (
	headerReferer      = "Referer"
	headerCacheControl = "Cache-Control"
	headerPragma       = "Pragma"

	cacheControlNoStore = "no-store, no-cache, must-revalidate, max-age=0"
	pragmaNoCache       = "no-cache"

	triggerPathPrefix = "/c/"

	pixelContentType = "image/jpeg"
)

//go:embed asset/pixel.jpg
var pixelBytes []byte

type Generator struct{}

func New() *Generator { return &Generator{} }

func (g *Generator) Type() token.Type { return token.TypeWebbug }

func (g *Generator) Generate(
	_ context.Context,
	t *token.Token,
	baseURL string,
) (generators.Artifact, error) {
	return generators.Artifact{
		Kind: generators.KindURL,
		URL:  strings.TrimRight(baseURL, "/") + triggerPathPrefix + t.ID,
	}, nil
}

func (g *Generator) Trigger(
	_ context.Context,
	t *token.Token,
	r *http.Request,
) (*event.Event, *generators.TriggerResponse, error) {
	body := bytes.Clone(pixelBytes)
	if t != nil && t.ArtifactSeed != nil {
		body = variedPixel(*t.ArtifactSeed)
	}

	resp := &generators.TriggerResponse{
		StatusCode:  http.StatusOK,
		ContentType: pixelContentType,
		Body:        body,
		ExtraHeaders: map[string]string{
			headerCacheControl: cacheControlNoStore,
			headerPragma:       pragmaNoCache,
		},
	}

	if t == nil {
		return nil, resp, nil
	}

	evt := &event.Event{
		TokenID:   t.ID,
		SourceIP:  middleware.RealIP(r),
		UserAgent: middleware.OptionalHeader(r.UserAgent()),
		Referer:   middleware.OptionalHeader(r.Header.Get(headerReferer)),
	}
	return evt, resp, nil
}

// variedPixel appends a deterministic run of bytes after the JPEG's EOI marker.
// Decoders ignore trailing bytes, so the image still renders, but its SHA-256
// differs per token — defeating byte-for-byte fingerprinting of the pixel.
func variedPixel(seed int64) []byte {
	seq := generators.NewSeededSequence(&seed)
	n := 8 + seq.Intn(24)
	extra := make([]byte, n)
	for i := range extra {
		extra[i] = byte(seq.Intn(256))
	}
	return append(bytes.Clone(pixelBytes), extra...)
}
