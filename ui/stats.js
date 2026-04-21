const grid=document.getElementById('grid'),statusEl=document.getElementById('status'),
refreshBtn=document.getElementById('refresh-btn'),liveBtn=document.getElementById('live-btn'),
modalBg=document.getElementById('modal-bg'),modalName=document.getElementById('modal-name'),
chartArea=document.getElementById('chart-area'),rangeSel=document.getElementById('range-sel');
let liveTimer=null,chartInst=null,chartContainer=null,currentContainer=null;

function esc(s){return s.replace(/&/g,'&amp;').replace(/</g,'&lt;').replace(/>/g,'&gt;')}

function cpuColor(milli){return milli>800?'crit':milli>400?'warn':'ok'}
function memCls(used,total){
	if(!total)return'ok';
	var pct=used/total*100;
	return pct>80?'crit':pct>60?'warn':'ok';
}

function fmtTime(u,vals,space){
	var minutes=parseInt(rangeSel.value);
	return vals.map(function(v){
		var d=new Date(v*1e3);
		if(minutes>1440){
			return d.toLocaleDateString([],{month:'short',day:'numeric'})+'\n'+d.toLocaleTimeString([],{hour:'2-digit',minute:'2-digit'});
		}
		return d.toLocaleTimeString([],{hour:'2-digit',minute:'2-digit',second:'2-digit'});
	});
}
function fmtCPU(u,vals){
	return vals.map(function(v){return v+'m'});
}
function fmtMem(u,vals){
	return vals.map(function(v){return v.toFixed(0)+' MB'});
}

function card(c){
	var mPct=c.mem_limit_mb?Math.min(c.mem_mb/c.mem_limit_mb*100,100):0;
	return '<div class="card">'+
'<div class="card-header"><span class="card-name">'+esc(c.name)+'</span><button class="chart-btn" onclick="openChart(\''+esc(c.name)+'\')">&#x1F4C8;</button></div>'+
'<div class="metric">'+
'<div class="metric-header"><span class="metric-label">CPU</span><span class="metric-value">'+c.cpu_milli+'m</span></div>'+
'<div class="bar-track"><div class="bar-fill '+cpuColor(c.cpu_milli)+'" style="width:'+Math.min(c.cpu_milli/10,100)+'%"></div></div>'+
'</div>'+
'<div class="metric">'+
'<div class="metric-header"><span class="metric-label">Memory</span><span class="metric-value">'+c.mem_mb.toFixed(1)+' / '+c.mem_limit_mb.toFixed(0)+' MB</span></div>'+
'<div class="bar-track"><div class="bar-fill '+memCls(c.mem_mb,c.mem_limit_mb)+'" style="width:'+mPct+'%"></div></div>'+
'</div>'+
'</div>';
}

async function load(){
	statusEl.textContent='Loading...';
	try{
		var r=await fetch('/api/stats');
		if(!r.ok)throw new Error('HTTP '+r.status);
		var data=await r.json();
		if(!data.length){grid.innerHTML='<div class="empty">No running containers</div>';statusEl.textContent='';return}
		data.sort(function(a,b){return a.name.localeCompare(b.name)});
		grid.innerHTML=data.map(card).join('');
		statusEl.textContent=new Date().toLocaleTimeString();
	}catch(e){grid.innerHTML='<div class="empty">'+esc(e.message)+'</div>';statusEl.textContent='Error'}
}

function openChart(name){
	currentContainer=name;
	modalName.textContent=name;
	modalBg.classList.add('open');
	loadChart();
}

function closeChart(){
	modalBg.classList.remove('open');
	if(chartInst){chartInst.destroy();chartInst=null}
	if(chartContainer&&chartContainer.parentNode)chartContainer.parentNode.removeChild(chartContainer);
	chartContainer=null;
}

async function loadChart(){
	if(chartInst){chartInst.destroy();chartInst=null}
	if(chartContainer&&chartContainer.parentNode)chartContainer.parentNode.removeChild(chartContainer);
	chartArea.innerHTML='<div class="chart-loading">Loading chart...</div>';

	try{
		var r=await fetch('/api/stats/history?container='+encodeURIComponent(currentContainer)+'&minutes='+rangeSel.value);
		if(!r.ok)throw new Error('HTTP '+r.status);
		var data=await r.json();
		if(!data.ts||!data.ts.length){chartArea.innerHTML='<div class="chart-loading">No history data yet</div>';return}
		renderChart(data);
	}catch(e){chartArea.innerHTML='<div class="chart-loading">Error: '+esc(e.message)+'</div>'}
}

function renderChart(data){
	chartArea.innerHTML='';
	chartContainer=document.createElement('div');
	chartContainer.className='chart-wrap';
	chartArea.appendChild(chartContainer);

	var opts={
		width:chartContainer.clientWidth,
		height:360,
		legend:{"show":false},
		scales:{"x":{},"y":{},"y2":{}},
		"axes":[
			{
				"stroke":"#6e7681",
				"grid":{"stroke":"rgba(110,118,129,0.15)"},
				"ticks":{"stroke":"#6e7681","size":3},
				"font":"11px -apple-system,sans-serif",
				"gap":6,
				"values":fmtTime,
				"rotate":-25
			},
			{
				"stroke":"#79c0ff",
				"grid":{"show":false},
				"ticks":{"stroke":"#79c0ff","size":3},
				"font":"11px 'Menlo','Consolas',monospace",
				"values":fmtCPU,
				"size":56,
				"gap":4
			},
			{
				"stroke":"#56d364",
				"grid":{"show":false},
				"ticks":{"stroke":"#56d364","size":3},
				"font":"11px 'Menlo','Consolas',monospace",
				"side":3,
				"values":fmtMem,
				"size":64,
				"gap":4
			}
		],
		"series":[
			{},
			{"stroke":"#79c0ff","width":1.5,"fill":"rgba(121,192,255,0.08)","label":"CPU","scale":"y","points":{"show":false}},
			{"stroke":"#56d364","width":1.5,"fill":"rgba(86,211,100,0.08)","label":"RAM","scale":"y2","points":{"show":false}}
		],
		"cursor":{
			"drag":{"x":true,"y":true},
			"focus":{"prox":30},
			"points":{
				"size":function(u,si){return si>0?6:0},
				"width":function(u,si){return si>0?2:0},
				"fill":function(u,si){return si==1?"rgba(121,192,255,0.3)":"rgba(86,211,100,0.3)"}
			},
			"tooltip":{
				"x":function(u){return new Date(u.data[0][u.idx]*1e3).toLocaleString()},
				"content":function(u){
					var i=u.idx;
					var cpu=u.data[1][i];
					var mem=u.data[2][i];
					return '<b>'+(cpu!==null?cpu+'m':'-')+'</b> CPU &nbsp; <b>'+(mem!==null?mem.toFixed(1)+' MB':'-')+'</b> RAM';
				}
			}
		}
	};

	chartInst=new uPlot(opts,[data.ts,data.cpu,data.mem],chartContainer);
}

rangeSel.addEventListener('change',function(){
	loadChart();
});

document.getElementById('modal-close').addEventListener('click',closeChart);
modalBg.addEventListener('click',function(e){if(e.target===modalBg)closeChart()});

refreshBtn.addEventListener('click',load);
liveBtn.addEventListener('click',function(){
	if(liveTimer){
		clearInterval(liveTimer);liveTimer=null;
		liveBtn.textContent='Live';liveBtn.className='live';
	}else{
		load();
		liveTimer=setInterval(load,2000);
		liveBtn.textContent='Stop';liveBtn.className='stop';
	}
});

load();
