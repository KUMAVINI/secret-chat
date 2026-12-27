// Command icon draws winres/icon.png: a speech bubble with a keyhole.
package main

import (
	"image"
	"image/color"
	"image/png"
	"log"
	"math"
	"os"
)

const (
	size  = 256
	scale = 4 // drawn larger and averaged, for smooth edges
)

func roundRect(x, y, x0, y0, x1, y1, r float64) bool {
	dx := math.Max(math.Max(x0+r-x, x-(x1-r)), 0)
	dy := math.Max(math.Max(y0+r-y, y-(y1-r)), 0)
	return x >= x0 && x <= x1 && y >= y0 && y <= y1 && dx*dx+dy*dy <= r*r
}

func at(x, y float64) color.NRGBA {
	green, white := color.NRGBA{0x13, 0x65, 0x4c, 0xff}, color.NRGBA{0xff, 0xff, 0xff, 0xff}
	switch {
	case !roundRect(x, y, 8, 8, 248, 248, 52):
		return color.NRGBA{}
	case math.Hypot(x-128, y-104) <= 21, // keyhole: a circle and a widening slot
		y > 104 && y <= 152 && math.Abs(x-128) <= 8+(y-104)*0.19:
		return green
	case roundRect(x, y, 48, 56, 208, 176, 34), // bubble and its tail
		x >= 76 && y >= 170 && y <= 212 && x <= 76+(212-y)*1.05:
		return white
	}
	return green
}

func main() {
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	for py := range size {
		for px := range size {
			var r, g, b, a float64
			for i := range scale * scale {
				c := at(float64(px)+(float64(i%scale)+.5)/scale, float64(py)+(float64(i/scale)+.5)/scale)
				w := float64(c.A)
				r, g, b, a = r+float64(c.R)*w, g+float64(c.G)*w, b+float64(c.B)*w, a+w
			}
			if a > 0 {
				img.SetNRGBA(px, py, color.NRGBA{uint8(r / a), uint8(g / a), uint8(b / a), uint8(a / scale / scale)})
			}
		}
	}
	f, err := os.Create("winres/icon.png")
	if err != nil {
		log.Fatal(err)
	}
	if err := png.Encode(f, img); err != nil {
		log.Fatal(err)
	}
	if err := f.Close(); err != nil {
		log.Fatal(err)
	}
}
