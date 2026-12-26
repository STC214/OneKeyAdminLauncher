package winui

import (
	"fmt"
	"strconv"
	"strings"
	"unsafe"

	"program-launch-manager/internal/config"
)

const idCloseGrace = 106

var (
	windowColor = rgb(15, 21, 32)
	cardColor   = rgb(23, 32, 48)
	inputColor  = rgb(17, 25, 39)
	textColor   = rgb(229, 237, 248)
	mutedColor  = rgb(156, 175, 200)
	accentColor = rgb(106, 174, 255)
	aliveColor  = rgb(115, 232, 174)
	errorColor  = rgb(255, 157, 167)

	procRoundRect   = gdi32.NewProc("RoundRect")
	procSelectGDI   = gdi32.NewProc("SelectObject")
	procGetStockGDI = gdi32.NewProc("GetStockObject")
	procDrawFocus   = user32.NewProc("DrawFocusRect")
)

type rowColumns struct {
	check, path, browse, uwp, status, selectProc, remove int32
}

func columnsFor(width int32) rowColumns {
	const right = 44
	return rowColumns{
		check: 27, path: 55, browse: width - right - 443, uwp: width - right - 353,
		status: width - right - 282, selectProc: width - right - 120, remove: width - right - 36,
	}
}

func parseCloseGrace(s string) (int, bool) {
	value, err := strconv.Atoi(strings.TrimSpace(s))
	return value, err == nil && value >= 0 && value <= config.MaxCloseGraceMS
}

func updateCloseGrace(hwnd uintptr) {
	if app.graceInput == 0 {
		return
	}
	grace, valid := parseCloseGrace(getText(app.graceInput))
	if valid && grace != app.cfg.CloseGraceMS {
		app.cfg.CloseGraceMS = grace
		markAutoSaveDirty()
	}
	invalidateDashboard(hwnd)
}

func invalidateDashboard(hwnd uintptr) {
	var rc rect
	procGetClientRect.Call(hwnd, uintptr(unsafe.Pointer(&rc)))
	rc.Bottom = min(rc.Bottom, rowStartY)
	procInvalidateRect.Call(hwnd, uintptr(unsafe.Pointer(&rc)), 0)
}

func paintDashboard(hwnd, hdc uintptr) {
	if hdc == 0 {
		return
	}
	var client rect
	procGetClientRect.Call(hwnd, uintptr(unsafe.Pointer(&client)))
	w := client.Right
	procFillRect.Call(hdc, uintptr(unsafe.Pointer(&client)), app.bgBrush)

	accent := createSolidBrush(accentColor)
	defer procDeleteObject.Call(accent)
	fillRounded(hdc, rect{18, 18, 22, 44}, accent, 4)
	label(hdc, app.titleFont, rect{32, 9, w - 260, 36}, "程序启动管理器", textColor, 0)
	label(hdc, app.font, rect{33, 36, w - 260, 57}, "一处管理常用程序的启动、运行状态和关闭", mutedColor, 0)

	enabled := 0
	for _, item := range app.cfg.Programs {
		if item.Enabled {
			enabled++
		}
	}
	const alignRight = 2
	label(hdc, app.font, rect{w - 240, 17, w - 25, 41}, fmt.Sprintf("已启用 %d / %d 项", enabled, len(app.cfg.Programs)), accentColor, alignRight)
	fillRounded(hdc, rect{18, 62, w - 18, 158}, app.panelBrush, 16)
	label(hdc, app.font, rect{34, 117, 175, 145}, "设置  ·  关闭等待", textColor, 0)
	hint, hintColor := fmt.Sprintf("毫秒   ·   0 = 立即强制关闭   ·   默认 %d", config.DefaultCloseGraceMS), mutedColor
	if _, ok := parseCloseGrace(getText(app.graceInput)); !ok {
		hint, hintColor = fmt.Sprintf("请输入 0–%d 的整数", config.MaxCloseGraceMS), errorColor
	}
	label(hdc, app.font, rect{254, 116, w - 32, 146}, hint, hintColor, 0)

	c := columnsFor(w)
	label(hdc, app.font, rect{c.path, 164, c.browse - 8, rowStartY}, "程序路径", mutedColor, 0)
	label(hdc, app.font, rect{c.uwp, 164, c.status - 8, rowStartY}, "类型", mutedColor, 0)
	label(hdc, app.font, rect{c.status, 164, c.selectProc - 8, rowStartY}, "运行状态", mutedColor, 0)
	label(hdc, app.font, rect{c.selectProc, 164, w - 44, rowStartY}, "管理", mutedColor, 0)

	if len(app.cfg.Programs) == 0 {
		fillRounded(hdc, rect{18, rowStartY + 8, w - 18, rowStartY + 122}, app.panelBrush, 16)
		label(hdc, app.titleFont, rect{32, rowStartY + 24, w - 32, rowStartY + 62}, "还没有添加程序", textColor, DT_CENTER)
		label(hdc, app.font, rect{32, rowStartY + 62, w - 32, rowStartY + 95}, "点击「添加程序」，然后选择要管理的程序。", mutedColor, DT_CENTER)
	}
	for i, row := range app.rows {
		if row.visible {
			y := rowStartY + int32(i)*rowHeight
			fillRounded(hdc, rect{18, y + 1, w - 34, y + rowHeight - 5}, app.panelBrush, 12)
		}
	}
}

func label(hdc, font uintptr, bounds rect, text string, color uint32, align uintptr) {
	old, _, _ := procSelectGDI.Call(hdc, font)
	defer procSelectGDI.Call(hdc, old)
	procSetBkMode.Call(hdc, TRANSPARENT)
	procSetTextColor.Call(hdc, uintptr(color))
	const endEllipsis = 0x8000
	procDrawText.Call(hdc, uintptr(unsafe.Pointer(utf16Ptr(text))), ^uintptr(0), uintptr(unsafe.Pointer(&bounds)), align|DT_VCENTER|DT_SINGLELINE|endEllipsis)
}

func fillRounded(hdc uintptr, bounds rect, brush uintptr, radius int32) {
	pen, _, _ := procGetStockGDI.Call(8) // NULL_PEN
	oldPen, _, _ := procSelectGDI.Call(hdc, pen)
	oldBrush, _, _ := procSelectGDI.Call(hdc, brush)
	procRoundRect.Call(hdc, uintptr(bounds.Left), uintptr(bounds.Top), uintptr(bounds.Right), uintptr(bounds.Bottom), uintptr(radius), uintptr(radius))
	procSelectGDI.Call(hdc, oldBrush)
	procSelectGDI.Call(hdc, oldPen)
}
