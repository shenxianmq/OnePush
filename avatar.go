package main

import (
	"bytes"
	"hash/fnv"
	"image"
	"image/color"
	"image/png"
	"math"
	"net/http"
	"net/url"
	"strings"
	"unicode"
)

// avatarGradients strictly excludes green/teal hues per user palette spec.
var avatarGradients = [][2]color.RGBA{
	{{0x52, 0xB8, 0xFF, 0xFF}, {0x00, 0x7A, 0xFF, 0xFF}}, // 0: Azure
	{{0x8B, 0x91, 0xFF, 0xFF}, {0x52, 0x58, 0xE0, 0xFF}}, // 1: Indigo
	{{0xFF, 0x8A, 0x6B, 0xFF}, {0xE0, 0x4A, 0x28, 0xFF}}, // 2: Coral
	{{0xF7, 0xBD, 0x64, 0xFF}, {0xC8, 0x7A, 0x16, 0xFF}}, // 3: Amber
	{{0xB8, 0x94, 0xFF, 0xFF}, {0x7B, 0x52, 0xE0, 0xFF}}, // 4: Wisteria
	{{0xFF, 0x85, 0xA8, 0xFF}, {0xD8, 0x3D, 0x6C, 0xFF}}, // 5: Rose
	{{0x63, 0x63, 0x66, 0xFF}, {0x3A, 0x3A, 0x3C, 0xFF}}, // 6: Neutral Charcoal (manual only, zero Slate)
}

func defaultGradIndex(channel string) int {
	h := fnv.New32a()
	_, _ = h.Write([]byte(normalizeChannelKey(channel)))
	// Auto-assign only across the 6 vibrant gradients (0..5), keeping neutral charcoal manual-only.
	return int(h.Sum32()) % 6
}

func (s *Server) handleChannelAvatar(w http.ResponseWriter, r *http.Request) {
	rawName := strings.TrimSpace(r.PathValue("name"))
	rawName = strings.TrimSuffix(rawName, ".png")
	if decoded, err := url.PathUnescape(rawName); err == nil {
		rawName = decoded
	}
	channel := normalizeChannelKey(rawName)

	gradIdx := defaultGradIndex(channel)
	cfgs := s.store.GetChannelConfigs()
	if cfg, ok := cfgs[channel]; ok && cfg.GradIndex != nil {
		idx := *cfg.GradIndex
		if idx >= 0 && idx < len(avatarGradients) {
			gradIdx = idx
		}
	}

	pngBytes := renderChannelAvatarPNG(channel, gradIdx, 192)
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "public, max-age=300")
	_, _ = w.Write(pngBytes)
}

func renderChannelAvatarPNG(channel string, gradIdx int, size int) []byte {
	if gradIdx < 0 || gradIdx >= len(avatarGradients) {
		gradIdx = 0
	}
	pair := avatarGradients[gradIdx]
	top, bot := pair[0], pair[1]

	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	fs := float64(size)
	for y := 0; y < size; y++ {
		t := float64(y) / fs
		for x := 0; x < size; x++ {
			dx := float64(x)/fs - 0.28
			dy := float64(y)/fs - 0.22
			dist := math.Sqrt(dx*dx + dy*dy)
			sheen := math.Max(0, 1.0-dist*1.45) * 0.14

			r := lerpU8(top.R, bot.R, t, sheen)
			g := lerpU8(top.G, bot.G, t, sheen)
			b := lerpU8(top.B, bot.B, t, sheen)
			img.SetNRGBA(x, y, color.NRGBA{R: r, G: g, B: b, A: 0xFF})
		}
	}

	// Render crisp centered glyph (ASCII monogram or clean geometric crest for non-ASCII).
	first := firstDisplayRune(channel)
	if glyph, ok := mono5x7[unicode.ToUpper(first)]; ok {
		draw5x7Glyph(img, glyph, size)
	} else {
		drawSignalMark(img, size)
	}

	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	return buf.Bytes()
}

func lerpU8(a, b uint8, t, sheen float64) uint8 {
	v := float64(a)*(1-t) + float64(b)*t
	v = v + (255.0-v)*sheen
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return uint8(math.Round(v))
}

func firstDisplayRune(s string) rune {
	for _, r := range strings.TrimSpace(s) {
		return r
	}
	return 'O'
}

func draw5x7Glyph(img *image.NRGBA, rows [7]string, size int) {
	cell := size / 12
	gw := 5 * cell
	gh := 7 * cell
	ox := (size - gw) / 2
	oy := (size - gh) / 2
	rad := float64(cell) * 0.35

	for rIdx, row := range rows {
		for cIdx, ch := range row {
			if ch != '#' {
				continue
			}
			x0 := ox + cIdx*cell
			y0 := oy + rIdx*cell
			for y := y0; y < y0+cell; y++ {
				for x := x0; x < x0+cell; x++ {
					// Subtle rounded cell corners for smooth monogram look.
					if rad > 1 {
						dx := math.Max(0, math.Abs(float64(x-x0)-float64(cell-1)/2)-(float64(cell)/2-rad))
						dy := math.Max(0, math.Abs(float64(y-y0)-float64(cell-1)/2)-(float64(cell)/2-rad))
						if dx*dx+dy*dy > rad*rad {
							continue
						}
					}
					img.SetNRGBA(x, y, color.NRGBA{R: 255, G: 255, B: 255, A: 245})
				}
			}
		}
	}
}

func drawSignalMark(img *image.NRGBA, size int) {
	cx := float64(size) * 0.36
	cy := float64(size) * 0.64
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			dx := float64(x) - cx
			dy := float64(y) - cy
			d := math.Hypot(dx, dy)
			// Base dot + two upper-right signal arcs
			inDot := d <= float64(size)*0.085
			inQ1 := dx >= -2 && dy <= 2
			inArc1 := inQ1 && math.Abs(d-float64(size)*0.22) <= float64(size)*0.042
			inArc2 := inQ1 && math.Abs(d-float64(size)*0.37) <= float64(size)*0.042
			if inDot || inArc1 || inArc2 {
				img.SetNRGBA(x, y, color.NRGBA{R: 255, G: 255, B: 255, A: 242})
			}
		}
	}
}

var mono5x7 = map[rune][7]string{
	'A': {".###.", "#...#", "#...#", "#####", "#...#", "#...#", "#...#"},
	'B': {"####.", "#...#", "#...#", "####.", "#...#", "#...#", "####."},
	'C': {".####", "#....", "#....", "#....", "#....", "#....", ".####"},
	'D': {"####.", "#...#", "#...#", "#...#", "#...#", "#...#", "####."},
	'E': {"#####", "#....", "#....", "####.", "#....", "#....", "#####"},
	'F': {"#####", "#....", "#....", "####.", "#....", "#....", "#...."},
	'G': {".####", "#....", "#....", "#..##", "#...#", "#...#", ".####"},
	'H': {"#...#", "#...#", "#...#", "#####", "#...#", "#...#", "#...#"},
	'I': {".###.", "..#..", "..#..", "..#..", "..#..", "..#..", ".###."},
	'J': {"..###", "...#.", "...#.", "...#.", "#..#.", "#..#.", ".##.."},
	'K': {"#...#", "#..#.", "#.#..", "##...", "#.#..", "#..#.", "#...#"},
	'L': {"#....", "#....", "#....", "#....", "#....", "#....", "#####"},
	'M': {"#...#", "##.##", "#.#.#", "#...#", "#...#", "#...#", "#...#"},
	'N': {"#...#", "##..#", "#.#.#", "#..##", "#...#", "#...#", "#...#"},
	'O': {".###.", "#...#", "#...#", "#...#", "#...#", "#...#", ".###."},
	'P': {"####.", "#...#", "#...#", "####.", "#....", "#....", "#...."},
	'Q': {".###.", "#...#", "#...#", "#...#", "#.#.#", "#..#.", ".##.#"},
	'R': {"####.", "#...#", "#...#", "####.", "#.#..", "#..#.", "#...#"},
	'S': {".####", "#....", "#....", ".###.", "....#", "....#", "####."},
	'T': {"#####", "..#..", "..#..", "..#..", "..#..", "..#..", "..#.."},
	'U': {"#...#", "#...#", "#...#", "#...#", "#...#", "#...#", ".###."},
	'V': {"#...#", "#...#", "#...#", "#...#", "#...#", ".#.#.", "..#.."},
	'W': {"#...#", "#...#", "#...#", "#...#", "#.#.#", "##.##", "#...#"},
	'X': {"#...#", "#...#", ".#.#.", "..#..", ".#.#.", "#...#", "#...#"},
	'Y': {"#...#", "#...#", ".#.#.", "..#..", "..#..", "..#..", "..#.."},
	'Z': {"#####", "....#", "...#.", "..#..", ".#...", "#....", "#####"},
	'0': {".###.", "#..##", "#.#.#", "#.#.#", "##..#", "#...#", ".###."},
	'1': {"..#..", ".##..", "..#..", "..#..", "..#..", "..#..", ".###."},
	'2': {".###.", "#...#", "....#", "..##.", ".#...", "#....", "#####"},
	'3': {"####.", "....#", "....#", ".###.", "....#", "....#", "####."},
	'4': {"#..#.", "#..#.", "#..#.", "#####", "...#.", "...#.", "...#."},
	'5': {"#####", "#....", "####.", "....#", "....#", "#...#", ".###."},
	'6': {".###.", "#....", "####.", "#...#", "#...#", "#...#", ".###."},
	'7': {"#####", "....#", "...#.", "..#..", ".#...", ".#...", ".#..."},
	'8': {".###.", "#...#", "#...#", ".###.", "#...#", "#...#", ".###."},
	'9': {".###.", "#...#", "#...#", ".####", "....#", "...#.", ".##.."},
}
